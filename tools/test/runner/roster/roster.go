// Package roster is THE list of Zettel test suites: the names
// tools/test/test-all.sh's --suites accepts and the merge gate selects from. It is
// the one place the list lives, and only the runner's module imports it: the
// merge gate (zettel's internal/merge) asks the tree it tests what to run
// (zettel/testrun/gatesuites), so it never names a suite that tree lacks.
package roster

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Kind is how a suite is turned into units.
type Kind int

const (
	// Script is one shell entry point run whole, as one unit.
	Script Kind = iota
	// SplitScript is a shell harness implementing --list and --only.
	SplitScript
	// ERT is the Emacs suite, split by test file.
	ERT
	// GoModule is a Go module's tests, split by top-level test.
	GoModule
	// Vitest is a TypeScript package: a typecheck, knip and split test files.
	Vitest
	// E2E is the cross-system Go suite: one build, its top-level tests split
	// into chunks.
	E2E
	// SourceCheck is a gate over source files (the byte-compiler, shellcheck):
	// a script implementing --list and --only whose items are the sources it
	// checks, repository-relative, each with a verdict of its own
	// (Suite.Sources).
	SourceCheck
)

// Language is what a SourceCheck suite's sources are written in, which decides
// how the files one source's check reads are found (zettel/testrun/internal/reuse).
type Language int

const (
	// Elisp sources read what they require and load.
	Elisp Language = iota + 1
	// Shell scripts read what they source.
	Shell
)

// Sources are what a SourceCheck suite checks.
type Sources struct {
	// Dirs are the subtrees every source lies in, spelled as Suite.Path is,
	// each ending in "/".
	Dirs     []string
	Language Language
}

// RunCondition is when a suite runs.
type RunCondition int

const (
	// RunsAlways: every run that selects the suite runs it, a full run
	// included.
	RunsAlways RunCondition = iota
	// RunsInCoverage: only a coverage run, since the suite checks the
	// coverage numbers themselves; a full coverage run includes it, and a run
	// without coverage that names it is refused.
	RunsInCoverage
	// RunsWhenNamed: only a run that names it; no full run includes it. For a
	// measurement that needs its own run (the e2e perf phase).
	RunsWhenNamed
)

// Batching is how a batched suite's files (Suite.Batched) are cut into batches,
// each one reuse unit run in one process (suites.BatchFiles): an area of more
// than Max files is cut into batches of at most Max, and an area of fewer than
// Min files is pooled with the suite's other small areas. A larger batch pays
// fewer process starts; a smaller one reruns fewer files after a change to one.
type Batching struct {
	Max, Min int
}

// DefaultBatching is the batching of a suite that declares none: a vitest
// process costs about 12s beyond its tests (2026-11-12), so a batch holds
// enough files to repay it.
var DefaultBatching = Batching{Max: 48, Min: 12}

// Label names the batching for the test-time series ("max48-min12").
func (b Batching) Label() string { return fmt.Sprintf("max%d-min%d", b.Max, b.Min) }

// Suite is one roster entry.
type Suite struct {
	Name string
	Kind Kind
	// Batch is a batched suite's own batching, measured for that suite;
	// nil is DefaultBatching. No other kind declares one (Check): a
	// source check always runs one source a batch (Batching).
	Batch *Batching
	// ERTFiles is an ERT suite's own test files: a glob (filepath.Match) of
	// file names in Path. The suite runs exactly the files it matches, each
	// chunk loading the shared helpers (test-helpers.el) first as every ERT
	// chunk does, and the helpers' own tests stay the suite's whose roster is
	// the aggregator's. Empty is every file src/emacs/lisp/test-zettel.el loads; that
	// aggregator may load no file another ERT suite of its directory matches
	// (suites.ERTFiles), so a file runs in one ERT suite alone. Any other kind
	// declares none (Check).
	ERTFiles string
	// Path is relative to the Zettel module root: the script for a Script
	// suite (or, when it starts with "/", relative to the repository root),
	// the module or package directory otherwise.
	Path string
	// Sources are what a SourceCheck suite checks; no other kind has any.
	Sources *Sources
	// Args are a Script suite's arguments.
	Args []string
	// Runs is when the suite runs; the zero value is in every run that
	// selects it.
	Runs RunCondition
	// Harness marks a suite that tests the module's own shell scripts in bin/,
	// which is the blast radius the merge gate gives a change under bin/. A
	// suite whose Reuse.Scripts hold bin/ is one without the mark (Harnesses).
	Harness bool
	// XCTest marks a script suite whose tests are XCTest cases; any other
	// script suite's are the cases its harness reports.
	XCTest bool
	// Rules marks a suite of repository-wide rule checks: tests that read the
	// module's sources and hold them to a structural rule (gofmt, one home per
	// pattern, the byte-compiler, shellcheck). A merge's gate runs the rule
	// suites it selects first, in a tests round of their own, and the rest only
	// once they pass, since no workspace's own targeted run ever names them.
	Rules bool
	// IntegrationTags, with IntegrationPackages, adds a GoModule suite's
	// build-tagged integration package to the suite: its tests compile only
	// under these tags, so the module's ordinary pass never sees them.
	IntegrationTags string
	// VetTags names build tags whose files no unit of the suite compiles
	// otherwise (a perf phase); each gets its own vet unit, so a
	// tagged file that stopped compiling fails the run instead of rotting.
	VetTags []string
	// IntegrationPackages is the `go list` pattern (relative to Path) the
	// integration pass covers.
	IntegrationPackages string
	// IntegrationConfig adds a Vitest suite's integration config (relative to
	// Path) to the suite: its files are a second split run under that config.
	IntegrationConfig string
	// VitestConfig is a Vitest suite's own config (relative to Path), whose
	// files are the suite's only ones, with VitestDir the directory (relative
	// to Path, ending in "/") every one of them lies in. A suite sharing its
	// package with the package's ordinary suite runs exactly its own files:
	// a file selected under VitestDir is its, the ordinary suite may run none
	// there (suites.vitestUnits refuses either config straying), and it runs
	// neither the package's typecheck nor its knip, which are the ordinary
	// suite's, nor coverage, since its files read sources rather than run
	// them. Empty is the package's vitest.config.ts. Any other kind declares
	// none (Check).
	VitestConfig string
	VitestDir    string
	// Lint makes the package's lint (`npm run lint`) a unit of this Vitest
	// suite with its own config, `<suite>:lint`: a rule over the package's
	// sources, so it belongs to the package's rule suite. Any other suite
	// declares none (Check).
	Lint bool
	// IntegrationBuild is the command (run in Path) that builds what the
	// integration files spawn, run once before any of them. Empty means none.
	IntegrationBuild []string
	// IntegrationEntries are the files (relative to Path) the integration
	// build compiles what the integration files spawn from: the bundle's
	// entry and the build script. Each is read by its import graph, and every
	// integration file's own input set reads them, so a change to what the
	// files spawn changes each file's key. Required whenever IntegrationBuild
	// is declared, and refused without it, on any kind but Vitest, or without
	// an IntegrationConfig (Check).
	IntegrationEntries []string
	// NpmDeps is the package (relative to the Zettel module root) whose
	// installed npm deps a Script suite's script reads. They are made to
	// satisfy the package's lockfile before the unit starts, since a confined
	// unit may write no dependency store and so can never install them itself.
	// The suite's input set then holds the package's lockfile, hashed, and its
	// node_modules, readable. Empty is none; any other kind declares none
	// (Check).
	NpmDeps string
	// Slots is a Script suite's width: the core slots its one unit holds.
	// Zero is one slot. A wider suite is told its width in
	// ZETTEL_UNIT_SLOTS and must cap itself to exactly that many cores.
	Slots int
	// Keeps is a Script suite's own directory of Zettel's home, by name, which
	// outlives the run and every checkout shares: what the suite makes there
	// once it need not make again. Empty is none. The suite is told its path in
	// ZETTEL_UNIT_KEPT. No reuse key holds what is in it, so the suite's script
	// must reach one verdict from it whatever it holds: empty, half used, or
	// written to by another run at that moment.
	Keeps string
	// MinUnits is the least number of units a SplitScript's groups are placed
	// in (fewer when it has fewer groups, or the host fewer slots). Zero leaves
	// the count to the planner, which cuts a suite only when its estimates say
	// the run would end sooner. A harness that mostly starts processes takes
	// two to four times its estimate on a busy host, so one that long as a
	// single unit is what the whole run ends up waiting for: MEASURED over
	// 2026-12-23's merge gates, build-frontend-harness was one unit in every
	// one and took up to 302 s of a 319 s run it was estimated at 82 s for.
	// Any other kind declares none, and one is no floor (Check).
	MinUnits int
	// TestParallel names the Go packages (by path relative to Path, "." for
	// the root) whose chunks overlap Tests of their top-level tests
	// (-test.parallel) on Slots cores. A package not named runs its tests one
	// at a time on one core.
	//
	// ONLY WAIT-BOUND PACKAGES ARE NAMED: tests that spend most of their wall
	// waiting on the processes they boot (a daemon, a store, a shim). MEASURED
	// on a full run (2026-10-11): those chunks held their slot at ~35% CPU one
	// test at a time; four at a time cut their wall 1.5-2.6x at ~0.9 cores
	// each, and eight at a time (2026-10-12) cut the full run's slot-seconds a
	// further 13% (2,056 -> 1,798) with every suite green.
	//
	// A CHUNK HOLDS THE CORES ITS OVERLAPPED TESTS USE TOGETHER. Every run on
	// the host shares one core budget (package cores) counted in widths, so a
	// chunk one slot wide that uses four spends three cores the budget never
	// gave it. MEASURED over the 100 runs before 2026-10-20 (each chunk's
	// reaped CPU over its wall): the chunks the run summary named as "not
	// pinned to its width" averaged 2.5 cores for daemon integration, 1.9
	// for e2e and 1.9 for sidecar integration, and daemon integration's
	// long chunks 1.0; store integration was never named. A chunk's short
	// bursts past its width are named by the summary still, and a package
	// whose chunks are named run after run needs its width raised.
	TestParallel map[string]Parallel
	// Programs names, per Go package (by path relative to Path, "." for the
	// root), the shared programs (by Program.Name) that package's tests run.
	// The run builds each program ONCE (Programs) and every chunk of a package
	// named here waits for it and reads it from ZETTEL_TEST_PROGRAMS.
	Programs map[string][]string
	// Reuse declares what the suite's units read beyond what the runner
	// derives (zettel/testrun/internal/reuse): a run skips every unit whose
	// inputs are byte-identical to inputs an earlier run passed that unit on.
	// EVERY SUITE DECLARES IT, or names why it never can in NeverReused; Check
	// refuses a suite with neither, or with both.
	Reuse *Reuse
	// NeverReused is why the suite can never be reused: it runs whole in
	// every run that selects it, unconfined, and is never recorded. Only a
	// suite whose reads no profile can confine (a harness that walks the whole
	// module) or whose verdict is not a function of its inputs (a latency
	// measurement) is named here.
	NeverReused string
	// Builds are the build directories the suite's run writes, spelled as
	// Path is, each ending in "/": a SwiftPM scratch path, whose build.db one
	// build at a time may hold. EACH IS THE SUITE'S ALONE: Check refuses two
	// suites declaring one directory, or one inside the other, since the
	// scheduler runs any two suites at once. A build of protoc-gen-swift and
	// the launcher suite once shared src/launcher/.build, and SwiftPM failed the
	// second with "database is locked" (2026-11-24).
	Builds []string
}

// Reuse is what a keyed suite's units read beyond what the runner derives for
// each of them (a Go package's build graph from `go list -deps -test`, a
// vitest file's import graph, an ERT file's loaded sources, a script suite's
// own script). Every unit runs under a profile refusing every read in the
// checkout outside ITS input set, so an input missing here fails the unit; it
// never lets a stale pass through.
//
// THE UNIT is what the runner records one pass for: a Go package (unit or
// integration, named by its path relative to Suite.Path, "." the root, and
// "[tags]" after a tagged pass's: "integration[integration]"), a vitest test
// file or an ERT test file (named by its path relative to Suite.Path), a
// source a SourceCheck suite checks (named by its path relative to the module
// root), a suite-wide check ("vet", "vet[perf]", "typecheck",
// "knip", "lint"), or, for a script or e2e
// suite, the whole suite (named "").
//
// Paths are spelled as Suite.Path is: relative to the module root, or to the
// repository root when they start with "/". A path ending in "/" is a whole
// subtree; any other path is one file.
//
// A MARKDOWN DOCUMENT IS PROSE UNLESS IT IS SAID TO BE READ. In every directory
// a unit reads, declared or derived, a ".md" file is keyed by its name and its
// executable bit alone and the unit's profile refuses its contents, so editing
// documentation reruns no test. A unit reads one, and is keyed by its contents,
// when a path here names that very file, when its code embeds or imports it, or
// when Markdown names a directory over it. A test that holds a document to the
// code declares that document under its own unit.
type Reuse struct {
	// Inputs are the files and subtrees EVERY unit of the suite reads as data:
	// for a script or e2e suite, everything it reads beyond its script.
	Inputs []string
	// Generated are subtrees the suite's own run builds or installs before it
	// reads them (a bundle the integration build writes, an npm install). They
	// are readable and never hashed, so each one must be produced by the run
	// itself from hashed inputs, never left over from an earlier one. The one
	// kind that is left over is an incremental check's state
	// (tools/test/runner/internal/typecheck), which tells every input by its hash.
	Generated []string
	// Lookups are files a tool of the suite looks for and passes over when
	// they are missing. One that is there is an input of every unit; where
	// none is, a unit may see so, which its profile refuses of any other
	// undeclared path. A file added there later moves every unit's key.
	Lookups []string
	// Markdown are the directories, each ending in "/", whose documents a unit
	// reads as data, by unit name; "" is every unit of the suite. It adds no
	// input: it says of the directories a unit already reads that the Markdown in
	// them is no prose. An entry that holds none is refused, and one that no
	// directory of its units holds (reuse.Derive).
	//
	// WHAT REMAINS UNKEYED of a document no declaration names is its size and its
	// times. The profile cannot refuse them without failing every walk that looks
	// at each entry's kind. No test reads either (2026-12-26); one that comes to
	// declares the document.
	Markdown map[string][]string
	// Units are what one unit reads beyond Inputs and its derived graph, by
	// unit name: the prompts, the vocabulary, the goldens, a tree a source
	// scan walks.
	Units map[string][]string
	// Never names each unit whose reads cannot be enumerated, with why: it
	// runs whenever its suite runs, under the suite's own envelope, and is
	// never recorded.
	Never map[string]string
	// Scripts are the directories a script suite's scripts come from: the
	// suite reads its script and, transitively, every script of these
	// directories one it reads NAMES, plus each directory's listing
	// (reuse.addScriptGraph). A change to a script it never names runs it
	// not, and a read of one it does not name is refused by its profile.
	Scripts []string
	// Imports are TypeScript and JavaScript files, or "/"-ended directories of
	// them, whose import graphs every unit reads (reuse.ImportGraph): the
	// files a suite hands to a node tool it starts itself, so what they import
	// is derived rather than listed by hand. Only a suite that is one unit
	// declares it (Check).
	Imports []string
	// SourcesOnly is a Go suite whose scans enumerate the trees it declares:
	// they read git's sources alone. The unit's profile refuses every path
	// git ignores (session state, build output, which no key reads), and the
	// run names those paths to the tests (testenv.IgnoredFile), whose walks
	// leave them out. Only a GoModule suite declares it (Check).
	SourcesOnly bool
	// HostFacts are what a unit's verdict reads of the HOST that no input, no
	// tool and no keyed variable holds (who is signed in, how the run's
	// processes are clamped), by unit name; "" is the one unit of a script
	// suite. Each fact's answer is part of the unit's key, so a pass made
	// under one answer is never reused under another. A batched suite
	// declares none (Check): its files are keyed one by one.
	HostFacts map[string][]HostFact
	// BindingBytes names the units ("" the one unit of a script suite) that
	// read the generated protobuf code as TEXT, comparing or searching its
	// very bytes: their keys hold those bytes, where every other unit's hold
	// the symbols its code names (reuse.Bindings), which a hand edit of a
	// generated file need not move. A batched suite names none (Check).
	BindingBytes []string
}

// HostFact is one thing a unit's verdict reads of the host.
type HostFact struct {
	// Name is the fact's name in the key and in a rerun's reason.
	Name string
	// Command prints the fact, run at the repository root: a program on the
	// runner's PATH, then its arguments. It is the checkout's own script, the
	// one the unit itself asks, so the key and the verdict read one thing.
	// Only its output's digest is kept, so a fact may hold a personal value.
	Command []string
	// Env names the variables Command reads beyond the keyed ones. The unit
	// is given them too, which its confinement otherwise drops.
	Env []string
}

// Parallel is how a wait-bound Go package's chunks overlap their tests.
type Parallel struct {
	// Tests is how many top-level tests a chunk overlaps (-test.parallel).
	Tests int
	// Slots is the core slots a chunk holds: the cores its overlapped tests
	// use together on average, as measured. At least one.
	Slots int
}

// Program is one binary a run builds ONCE, into its programs directory, for
// every test process of every suite that runs it.
type Program struct {
	// Name is the binary's file name in the programs directory, and the name
	// a test asks testenv.Program for.
	Name string
	// Owner is the suite whose system the program is: the run reports the
	// program's build under it when it is selected, and otherwise under the
	// first selected suite that runs the program.
	Owner string
	// Module is the Go module directory, relative to the Zettel module
	// root; Package is the package built, relative to Module.
	Module, Package string
	// Links are the -X bindings the build sets.
	Links []ProgramLink
	// Fake marks harness scaffolding rather than a system under test. A
	// coverage run never instruments one: a fake inherits the environment of
	// the system that spawns it, so its counters would land in that system's
	// coverage directory and read as covered production code.
	Fake bool
}

// ProgramLink binds the package variable Var, at link time, to the path of the
// run's program Program, or to Value. Exactly one of the two is set.
type ProgramLink struct {
	Var     string
	Program string
	// Value is what Var holds when it names no program of the run: a path no
	// file can hold, which keeps a build off a host tool, or the bare name of
	// a stand-in only a test's own PATH holds.
	Value string
}

// Flag is the link as the linker's -X flag, for a run that keeps its programs
// in PROGRAMSDIR.
func (l ProgramLink) Flag(programsDir string) string {
	if l.Program != "" {
		return "-X " + l.Var + "=" + filepath.Join(programsDir, l.Program)
	}
	return "-X " + l.Var + "=" + l.Value
}

// noGitHub and noSlack keep a test build's `gh` and `gns` off the host: each
// is a path no file can hold.
var (
	noGitHub = ProgramLink{Var: "zettel/services/watcher/internal/ghclient.ghBinary", Value: "/dev/null/no-github-in-tests"}
	noSlack  = ProgramLink{Var: "zettel/shared/gnsclient.gnsBinary", Value: "/dev/null/no-slack-in-tests"}
)

// Programs is every program a run may build. A test build of the daemon runs
// the mocked git and reaches neither GitHub nor Slack by construction. Each
// program's links are the ones the daemon's integration harness gives its own
// build of it (harness.MockedGitLink and its neighbors), which its tests hold.
var Programs = []Program{
	{Name: "zettel", Owner: "daemon", Module: "src/daemon", Package: "./cmd/zettel",
		Links: []ProgramLink{{Var: "zettel/shared/gitclient.gitBinary", Program: "git"}, noGitHub, noSlack}},
	{Name: "fakeshim", Owner: "daemon", Module: "src/daemon", Package: "./integration/fakeshim", Fake: true},
	{Name: "git", Owner: "daemon", Module: "src/daemon", Package: "./integration/fakegit/git", Fake: true},
	{Name: "shim-store", Owner: "store", Module: "src/store", Package: "."},
	{Name: "shim-claude-sidecar", Owner: "sidecar", Module: "src/sidecar/claude", Package: "."},
	{Name: "shim-lock", Owner: "lock", Module: "src/shim/lock", Package: "."},
	{Name: "vendor-holder", Owner: "vendor-holder", Module: "src/shim/vendor-holder", Package: "."},
	{Name: "learn", Owner: "learn", Module: "src/services/learn", Package: "."},
	{Name: "zettel-tests", Owner: "testservice", Module: "tools/test/service", Package: "."},
	{Name: "zettel-wifi", Owner: "daemon", Module: "src/services/wifi", Package: "."},
	{Name: "zettel-login", Owner: "daemon", Module: "src/services/login", Package: "."},
	{Name: "zettel-chessboard", Owner: "daemon", Module: "src/services/chessboard", Package: "."},
	{Name: "zettel-newsdigest", Owner: "daemon", Module: "src/services/news-digest", Package: "."},
	// The Resource Manager's reaper runs git, so it is linked to the scripted
	// git as the daemon is.
	{Name: "zettel-resources", Owner: "daemon", Module: "src/services/resources", Package: ".",
		Links: []ProgramLink{{Var: "zettel/shared/gitclient.gitBinary", Program: "git"}}},
	// The Watcher's gh is a script its test writes and puts on its PATH
	// (harness.ScriptedGitHub), under a name no host holds, so a Watcher given
	// no script reaches nothing.
	{Name: "zettel-watcher", Owner: "daemon", Module: "src/services/watcher", Package: ".",
		Links: []ProgramLink{{Var: "zettel/services/watcher/internal/ghclient.ghBinary", Value: "zettel-scripted-gh"}, noSlack}},
}

// CoverageSystems are the suites whose code is a system the coverage
// baseline measures: each one's statement coverage, every tier together, is
// the reference a test removal is held to (tools/test/runner/coverage-baseline.json).
// The generated protobufs, the test tooling and the e2e harness are not.
var CoverageSystems = []string{"daemon", "shared", "chessboard", "login", "news-digest", "resources", "watcher", "wifi", "sidecar", "store", "lock", "vendor-holder", "logging", "protohelpers", "webapp", "shim"}

// LookupProgram answers the program named name.
func LookupProgram(name string) (Program, bool) {
	for _, p := range Programs {
		if p.Name == name {
			return p, true
		}
	}
	return Program{}, false
}

// swiftLinkerLookup is what the linker of a swift build of the launcher's
// package looks for: it takes the "@loader_path" of a library's own search path
// for a file of that name in the directory swift build works in, and fails where
// it is refused.
const swiftLinkerLookup = "src/launcher/loader_path"

// Suites is the roster. Order is report order only; the scheduler decides run
// order.
var Suites = []Suite{
	{Name: "orchestrator-harness", Kind: Script, Path: "tools/test/test-test-all.sh", Harness: true, Reuse: scripts(fakeGitScripts, "src/emacs/lisp/test-zettel.el", "tools/test/test_time.csv", "tools/test/runner/")},
	{Name: "logging-density-harness", Kind: Script, Path: "tools/lint/test-report-logging-density.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "build-frontend-harness", Kind: SplitScript, Path: "tools/build/test-build-frontend.sh", Harness: true, MinUnits: 4,
		Reuse: scripts(moduleScripts, "src/daemon/internal/checkout/checkout.go", "src/daemon/internal/builtconfig/", "src/proto/vocab/staged-build.json", "tools/test/runner/internal/reuse/testdata/npm-records.json", ".zettel/layout.json",
			"src/webapp/vite-cache.ts", "src/shim/claude/vite-cache.ts")},
	// The cases of tools/test/background.sh itself. That every test entry point runs
	// through it is a scan of the checkout, repo-scans' checkoutscans. One case
	// asserts that the priority the harness runs at is not clamped, which the
	// host decides (a clamped ancestor), so the clamp is part of its key.
	{Name: "background-harness", Kind: Script, Path: "tools/test/test-background.sh", Harness: true,
		Reuse: &Reuse{Scripts: moduleScripts, HostFacts: map[string][]HostFact{
			"": {{Name: "the run's CPU clamp", Command: []string{"python3", "tools/test/cpu-clamp.py"}}},
		}}},
	{Name: "e2e-perf-harness", Kind: Script, Path: "tools/test/test-e2e-perf.sh", Harness: true, Reuse: scripts(moduleScripts)},
	// Temporary for the reorganization: removed with the forwarders it tests.
	{Name: "forwarders-harness", Kind: Script, Path: "tools/test/test-forwarders.sh", Harness: true, Reuse: scripts(moduleScripts, "bin/test-all.sh.accepts", "tools/test/test-all.sh.accepts")},
	{Name: "cpu-load-harness", Kind: Script, Path: "tools/test/test-with-cpu-load.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "store-reset-harness", Kind: Script, Path: "tools/diagnose/test-store-reset.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "home-lib-harness", Kind: Script, Path: "tools/lib/test-lib-home.sh", Harness: true, Reuse: scripts(moduleScripts, "src/proto/vocab/home.json")},
	{Name: "layout-lib-harness", Kind: Script, Path: "tools/lib/test-lib-layout.sh", Harness: true, Reuse: scripts(moduleScripts, "src/proto/vocab/layout.json", ".zettel/layout.json")},
	{Name: "zettel-emacs-harness", Kind: Script, Path: "tools/install/test-zettel-emacs.sh", Harness: true,
		Reuse: scripts(moduleScripts, "bin/zettel-emacs", "bin/zettel-emacs-refresh", "src/launcher/EmacsStarter/",
			"src/emacs/init/", ".zettel/layout.json", "src/emacs/lisp/checkout-layout.el", "src/emacs/lisp/home.el", "src/emacs/lisp/log-site.el", "src/emacs/lisp/warning-route.el", "src/emacs/lisp/user-config.el", "src/emacs/lisp/keys.el")},
	{Name: "requirements-harness", Kind: SplitScript, Path: "tools/install/test-requirements.sh", Harness: true, MinUnits: 4, Reuse: scripts(moduleScripts, "src/launcher/EmacsStarter/starter.c", "src/proto/vocab/staged-build.json", ".zettel/layout.json")},
	// The module's own manifests, read through the runner requirements-harness
	// tests on fixtures. A requirements.json added where no manifest includes
	// it is found by repo-scans' checkoutscans.
	{Name: "requirements-manifests-harness", Kind: Script, Path: "tools/install/test-requirements-manifests.sh", Harness: true, Reuse: scripts(moduleScripts, manifestInputs...)},
	{Name: "push-release-harness", Kind: Script, Path: "tools/deploy/test-push-release.sh", Harness: true, Reuse: scripts(fakeGitScripts)},
	{Name: "land-direct-harness", Kind: Script, Path: "tools/deploy/test-land-direct.sh", Harness: true, Reuse: scripts(fakeGitScripts)},
	{Name: "slack-merged-reaction-harness", Kind: Script, Path: "tools/deploy/test-slack-merged-reaction.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "deploy-stamp-lib-harness", Kind: Script, Path: "tools/lib/test-lib-deploy-stamp.sh", Harness: true, NpmDeps: "src/shim/claude", Reuse: scripts(fakeGitScripts)},
	{Name: "poll-lib-harness", Kind: Script, Path: "tools/lib/test-lib-poll.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "stat-lib-harness", Kind: Script, Path: "tools/lib/test-lib-stat.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "build-launcher-harness", Kind: Script, Path: "tools/build/test-build-launcher.sh", Harness: true, Reuse: scripts(moduleScripts, "requirements.json", "src/launcher/Bundle/", "src/proto/vocab/staged-build.json", ".zettel/layout.json")},
	{Name: "bounded-lib-harness", Kind: Script, Path: "tools/lib/test-lib-bounded.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "swift-store-harness", Kind: Script, Path: "tools/build/test-swift-store.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "signing-lib-harness", Kind: Script, Path: "tools/lib/test-lib-signing.sh", Harness: true, Reuse: scripts(moduleScripts, "requirements.json", "wifi-helper/", "src/services/wifi/helper/", ".zettel/layout.json")},
	{Name: "service-lib-harness", Kind: Script, Path: "tools/lib/test-lib-service.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "linux-vm-harness", Kind: Script, Path: "tools/install/test-linux-vm.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "worktrees-lib-harness", Kind: Script, Path: "tools/lib/test-lib-worktrees.sh", Harness: true, Reuse: scripts(fakeGitScripts)},
	{Name: "fake-git-fixture-lib-harness", Kind: Script, Path: "tools/lib/test-lib-fake-git-fixture.sh", Harness: true, Reuse: scripts(fakeGitScripts)},
	{Name: "wifi-helper-harness", Kind: Script, Path: "tools/test/test-wifi-helper.sh", Harness: true, Reuse: scripts(moduleScripts, "wifi-helper/", "src/services/wifi/helper/", "src/proto/vocab/staged-build.json")},
	{Name: "harness-report-lib-harness", Kind: Script, Path: "tools/lib/test-lib-harness-report.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "harness-stub-lib-harness", Kind: Script, Path: "tools/lib/test-lib-harness-stub.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "runtime-harness", Kind: Script, Path: "tools/deploy/test-zettel-runtime.sh", Harness: true, Reuse: scripts(moduleScripts, "bin/zettel", "src/emacs/lisp/elisp-build.el", ".zettel/layout.json")},
	{Name: "contract-check-harness", Kind: Script, Path: "tools/deploy/test-daemon-contract-current.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "readiness-harness", Kind: SplitScript, Path: "tools/diagnose/test-readiness-report.sh", Harness: true, Reuse: scripts(moduleScripts, "src/proto/vocab/staged-build.json", ".zettel/layout.json", "src/daemon/requirements.json")},
	{Name: "test-split-harness", Kind: Script, Path: "tools/lib/test-lib-test-split.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "logs-harness", Kind: Script, Path: "tools/diagnose/test-logs.sh", Harness: true, Reuse: scripts(moduleScripts, "src/proto/vocab/log-repeats.json")},
	{Name: "deploy-hook-probe-harness", Kind: Script, Path: "tools/deploy/test-deploy-hook-probe.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "profile-zettel-harness", Kind: Script, Path: "tools/diagnose/test-profile-zettel.sh", Harness: true, Reuse: scripts(moduleScripts, "src/proto/vocab/")},
	{Name: "metrics-skill-harness", Kind: Script, Path: "skills/zettel-metrics/test-run.sh", Reuse: scripts(moduleScripts, "skills/zettel-metrics/", "src/proto/vocab/latencies.json")},
	{Name: "gns-auth-renew-skill-harness", Kind: Script, Path: "skills/gns-auth-renew/test-run.sh", Reuse: scripts(moduleScripts, "skills/gns-auth-renew/")},
	// The launcher, Zettel.app (src/launcher/, Swift): its XCTest cases through
	// SwiftPM. From outside its package it reads its generated bindings and
	// the two contracts its cases hold it to. The prose and the installer's
	// files in src/launcher/ are none of its inputs.
	{Name: "launcher", Kind: Script, Path: "src/launcher/test.sh", XCTest: true,
		Reuse: &Reuse{Inputs: []string{"src/launcher/Package.swift", "src/launcher/Package.resolved",
			"src/launcher/Sources/", "src/launcher/Tests/", "src/launcher/Bundle/Info.plist", "src/proto/gen/swift/",
			"src/proto/vocab/log-timestamp.json", "src/proto/vocab/home.json"},
			Generated: []string{"src/launcher/.build/"}, Lookups: []string{swiftLinkerLookup}},
		Builds: []string{"src/launcher/.build/"}},
	{Name: "personal-values-harness", Kind: Script, Path: "tools/lint/test-check-personal-values.sh", Harness: true,
		// The check run over the module's own files is repo-scans' checkoutscans.
		Reuse: &Reuse{Scripts: moduleScripts, Imports: []string{"tools/lint/check-personal-values.mjs"}}},
	{Name: "byte-compile-harness", Kind: Script, Path: "tools/lint/test-byte-compile.sh", Harness: true, Reuse: scripts(moduleScripts, "tools/lint/compiled-modules.el", "src/emacs/lisp/home.el", "src/emacs/lisp/checkout-layout.el", "src/emacs/lisp/elisp-cache.el", ".zettel/layout.json")},
	{Name: "shellcheck-harness", Kind: Script, Path: "tools/lint/test-shellcheck.sh", Harness: true, Reuse: scripts(moduleScripts)},
	{Name: "doctor-harness", Kind: Script, Path: "tools/diagnose/test-agent-shim-doctor.sh", Reuse: scripts(moduleScripts)},
	{Name: "bounce-harness", Kind: Script, Path: "tools/deploy/test-bounce-zettel-forcefully.sh", Reuse: scripts(moduleScripts, ".zettel/layout.json")},
	{Name: "log-discovery-harness", Kind: Script, Path: "tools/diagnose/test-zettel-log-discovery.sh", Reuse: scripts(moduleScripts)},
	{Name: "second-install-harness", Kind: Script, Path: "tools/install/second-install/test-second-install.sh", Reuse: scripts(moduleScripts)},
	{Name: "precommit-harness", Kind: Script, Path: ".githooks/test-pre-commit.sh", Reuse: scripts(fakeGitScripts)},
	{Name: "safe-test-run-harness", Kind: Script, Path: ".claude/test-safe-test-run.sh", Reuse: scripts(fakeGitScripts, "src/emacs/lisp/test-zettel.el")},
	{Name: "merge-queue-hook-harness", Kind: Script, Path: ".githooks/test-reference-transaction.sh", Reuse: scripts(fakeGitScripts)},
	{Name: "release-tag-hook-harness", Kind: Script, Path: ".githooks/test-pre-push.sh", Reuse: scripts(fakeGitScripts)},
	{Name: "install-harness", Kind: Script, Path: "tools/install/test-zettel-install.sh", Reuse: scripts(fakeGitScripts, ".zettel/layout.json")},
	{Name: "workspace-cli-harness", Kind: Script, Path: "tools/diagnose/test-zettel_workspace.sh", Reuse: scripts(fakeGitScripts)},
	{Name: "workspace-open-cli-harness", Kind: Script, Path: "tools/diagnose/test-zettel_workspace_open.sh", Reuse: scripts(fakeGitScripts)},
	{Name: "ert", Kind: ERT, Path: "src/emacs/lisp", Reuse: &Reuse{Units: map[string][]string{
		// EACH FILE NAMED HERE RUNS IN A BATCH OF ITS OWN
		// (suites.ertRunsAlone): a batch's sandbox holds what every file of it
		// may read, so beside others it would hide their undeclared reads of
		// the same data. Each entry costs one more Emacs start when it reruns.
		//
		// What a test file reads from the suite's directory as data.
		// A file that lists src/emacs/lisp/ itself belongs in ert-rules, whose every
		// file reads all of it.
		"test-threads.el": {"src/emacs/lisp/open-chats.zettel-workspace-chats"},
		"test-spell.el":   {"src/emacs/lisp/requirements.json"},
		// What a test file reads or loads from beside it.
		"test-emoji.el":                     {"src/emacs/prepare-commit-msg-emoji.sh"},
		"test-doom-adapter.el":              {"src/emacs/doom/"},
		"test-doom-adapter-perspectives.el": {"src/emacs/doom/"},
		"test-zettel-env.el":                {"src/emacs/init/"},
		"test-zettel-packages.el":           {"src/emacs/init/"},
		"test-zettel-prepare.el":            {"src/emacs/init/"},
		"test-zettel-prepared.el":           {"src/emacs/init/"},
		"test-zettel-after-start.el":        {"src/emacs/init/"},
	}, Inputs: ertInputs}},
	// THE ELISP RULE TESTS: every ert-deftest that reads the module's elisp
	// sources as data and holds them to a structural rule ("no file calls X
	// but Y", "every Z goes through one helper"). Their own suite, so the
	// merge gate runs them first (Rules) without the whole ERT suite; src/emacs/lisp/test-rules-scan.el fails a source-reading test anywhere
	// else. They read every elisp source and suite in src/emacs/lisp/, and the Doom
	// module files at the root, as data.
	{Name: "ert-rules", Kind: ERT, Path: "src/emacs/lisp", ERTFiles: "test-rules-*.el", Rules: true,
		Reuse: &Reuse{Inputs: append([]string{"src/emacs/lisp/", "config.el", "doctor.el", "packages.el", "src/emacs/init/", "src/emacs/doom/", "skills/", "src/emacs/prepare-commit-msg-emoji.sh"}, ertInputs...)}},
	{Name: "testrun", Kind: GoModule, Path: "tools/test/runner", Reuse: &Reuse{
		// The canonical timing history, which the runner's own test parses.
		// Its tests find the module's root by listing it, and its scans walk
		// the runner's own tree.
		Inputs: []string{".", "tools/test/runner/"},
		Units: map[string][]string{
			// The flags tools/test/test-all.sh declares it takes, each parsed by a test.
			"internal/cli":   {"tools/test/test_time.csv", "tools/test/test-all.sh.accepts"},
			"caselist":       {"src/daemon/cmd/zettel/testredundancycli.go"},
			"internal/cover": {"tests/e2e/kit/webapplayer.go"},
			"reap":           {"src/daemon/integration/harness/runroot.go"},
			// Their tests list the runner's ERT driver directory, the
			// daemon's and the webapp's trees, and the module's root.
			"gofunc":                            {"tests/e2e/"},
			"internal/redundancy/vitestmeasure": {"src/webapp"},
			// Its tests read every typechecked package's script and ignores,
			// and the lint's script and config.
			"internal/typecheck": {"src/webapp/package.json", "src/webapp/.gitignore", "src/webapp/bin/lint.mjs", "src/webapp/eslint.config.js", "src/shim/claude/package.json", "src/shim/claude/.gitignore"},
		},
		Never: map[string]string{
			"internal/confine":          "its tests apply seatbelt profiles themselves, and the kernel refuses a sandbox inside another",
			"internal/reuse":            "its tests have never run under a profile: they held the sandbox tests now in internal/confine",
			"internal/redundancy/fence": "its tests run commands inside the fence's own seatbelt profile, and the kernel refuses a sandbox inside another",
			"roster":                    "its tests walk the whole repository for every path the roster names",
			"internal/suites":           "its tests plan every roster suite against the real tree, running the go command and Emacs over it",
			"internal/run":              "its test walks the whole module for every Go test file",
			"internal/testdir":          "its test walks the whole module for every Go test file",
			"testenv":                   "its test walks the whole module for every suite's program use",
		}}},
	// THE INTEGRATION SUITES RIDE THEIR SYSTEM'S SUITE, so a full run and
	// `--suites daemon` (or webapp, shim) run unit and integration together,
	// as the owner's test policy asks of one complete change set (AGENTS.md,
	// "When to run which tests"). They used to be outside the roster entirely
	// (`make integration`, `npm run test:integration`), and so outside the
	// host slot too.
	{Name: "daemon", Kind: GoModule, Path: "src/daemon",
		IntegrationTags: "integration", IntegrationPackages: "./integration",
		TestParallel: map[string]Parallel{"integration": {Tests: 8, Slots: 2}},
		Programs:     map[string][]string{"integration": {"zettel", "fakeshim", "git", "zettel-tests", "zettel-wifi", "zettel-login", "zettel-chessboard", "zettel-newsdigest", "zettel-resources", "zettel-watcher"}},
		// EACH PACKAGE IS REUSED ON ITS OWN, keyed on the build graph `go list
		// -deps -test` names for it; what its tests read beyond that graph is
		// declared per package, and every other read in the checkout is
		// refused while it runs.
		Reuse: &Reuse{Units: daemonUnitInputs,
			// The mocked git's link is tested on a main package that only the
			// build's overlay holds, and go looks for its directory on disk
			// (integration/harness, TestTheTestLinksReachTheirSeams).
			Lookups: []string{"src/daemon/seamprobe"},
			// The briefs are what the daemon says, and a test holds each skill's
			// text to the commands the CLI has.
			Markdown: map[string][]string{"": {"harness/prompts/"}, "cmd/zettel": {"skills/"}}}},
	{Name: "sidecar", Kind: GoModule, Path: "src/sidecar/claude", TestParallel: map[string]Parallel{"integration": {Tests: 8, Slots: 2}},
		Programs: map[string][]string{"integration": {"shim-claude-sidecar"}},
		Reuse: &Reuse{Units: map[string][]string{
			// The root package's scans walk the sidecar's own tree.
			".": {"src/sidecar/claude/"},
		}, Inputs: []string{
			"src/proto/vocab/zettel-tools.json", "src/proto/vocab/exempt-tools.json", "src/proto/vocab/keepalive-prompt.json", "tests/testdata/corpus/", "src/sidecar/claude/testdata/projects/",
			// The mocked vendor's scenarios, as the shim's suite generates and
			// keeps them fresh: this suite reads their files and never boots
			// the shim.
			"tests/testdata/scenario-goldens/",
			// internal/recorded holds its home-token rule to the shim's capture
			// tooling's own vectors and script.
			"src/shim/claude/scripts/capture/",
			// internal/convert holds its notice reading to the one the shim's
			// stream gives the same notices.
			"tests/testdata/vendor-notices/",
		}}},
	// None of its integration tests calls t.Parallel (they share one store),
	// so the package overlaps nothing and is not named in TestParallel.
	{Name: "store", Kind: GoModule, Path: "src/store",
		Programs: map[string][]string{"integration": {"shim-store"}},
		// internal/testclose's scan walks the store's own tree, and
		// internal/history renders the stored-line cases the shim's reader
		// renders too.
		Reuse: &Reuse{Inputs: []string{"src/store/", "tests/testdata/history-golden/"}}},
	// Its root package's log site scan walks the lock holder's own tree.
	{Name: "lock", Kind: GoModule, Path: "src/shim/lock", Reuse: &Reuse{Units: map[string][]string{".": {"src/shim/lock/"}}}},
	// THE SOCKET HOLDER, which keeps the store's and the daemon's listening
	// sockets open across every restart of the servers on them.
	// Its root package's log site scan walks the holder's own tree.
	{Name: "sockethold", Kind: GoModule, Path: "src/sockethold", Reuse: &Reuse{Inputs: []string{"src/logging/go/sockethold/"},
		Units: map[string][]string{".": {"src/sockethold/"}}}},
	// THE VENDOR HOLDER, which keeps a shim's vendor child alive across the
	// shim's replacement. Its tests re-execute their own binary as the child.
	// Its root package's log site scan walks the holder's own tree.
	{Name: "vendor-holder", Kind: GoModule, Path: "src/shim/vendor-holder", Reuse: &Reuse{Units: map[string][]string{".": {"src/shim/vendor-holder/"}}}},
	{Name: "learn", Kind: GoModule, Path: "src/services/learn", Programs: map[string][]string{"integration": {"learn"}},
		Reuse: &Reuse{Inputs: []string{"src/services/learn/"}}},
	// WHAT THE DAEMON AND THE AUXILIARY SERVICES SHARE, a module of its own.
	{Name: "shared", Kind: GoModule, Path: "src/shared",
		Reuse: &Reuse{Units: sharedUnitInputs,
			Markdown: map[string][]string{"prompts": {"harness/prompts/"}}}},
	// THE AUXILIARY SERVICES, each a module of its own, so a change to the
	// daemon reruns none of their tests but those that hold them to the
	// daemon's own schema and contract.
	{Name: "chessboard", Kind: GoModule, Path: "src/services/chessboard", Reuse: &Reuse{}},
	{Name: "login", Kind: GoModule, Path: "src/services/login", Reuse: &Reuse{}},
	{Name: "news-digest", Kind: GoModule, Path: "src/services/news-digest",
		Reuse: &Reuse{Units: map[string][]string{"internal/newsdigest": {"harness/prompts/"}},
			Markdown: map[string][]string{"internal/newsdigest": {"harness/prompts/"}}}},
	{Name: "resources", Kind: GoModule, Path: "src/services/resources", Reuse: &Reuse{}},
	{Name: "watcher", Kind: GoModule, Path: "src/services/watcher",
		Reuse: &Reuse{Units: map[string][]string{"internal/slackwatch": {"harness/prompts/"}},
			Markdown: map[string][]string{"internal/slackwatch": {"harness/prompts/"}}}},
	{Name: "wifi", Kind: GoModule, Path: "src/services/wifi", Reuse: &Reuse{}},
	// THE TEST SERVICE, which owns every merge gate's run so a daemon deploy
	// never cuts one. Its tests start real child processes of its own.
	{Name: "testservice", Kind: GoModule, Path: "tools/test/service", Reuse: &Reuse{Inputs: []string{"tools/test/service/"}}},
	// Its root package's log site scan walks the module's own tree.
	{Name: "logging", Kind: GoModule, Path: "src/logging/go", Reuse: &Reuse{Inputs: []string{"src/proto/vocab/"},
		Units: map[string][]string{".": {"src/logging/go/"}}}},
	{Name: "protohelpers", Kind: GoModule, Path: "src/proto/helpers/go", Reuse: &Reuse{Units: map[string][]string{
		// The elisp codec's guard reads every codec file it holds to the
		// proto.
		"elispcodec": {"src/emacs/lisp/"},
	}}},
	// THE ERT SUITE'S FAKE DAEMON IS TESTED AS ITS OWN MODULE: the ert suite
	// only builds the binary, so until 2026-11-15 its Go tests gated no
	// landing and every change to them was run by hand. Its tests read only
	// their own package's sources.
	{Name: "fakedaemon", Kind: GoModule, Path: "src/emacs/lisp/testsupport/fakedaemon", Reuse: &Reuse{}},
	// The tests that read more than one system's tree: the merge gate's
	// selection checked against every suite's real dependencies, the
	// mock-rule source scan, the scans pinning that every Go reader goes
	// through the proto helpers, and the daemon's rule tests. Their own
	// module, so no system's reuse key covers the other systems' trees.
	// THE SCANS ARE GROUPED INTO PACKAGES BY WHAT THEY READ, and each package
	// declares exactly those trees, so a landing reruns only the scans it can
	// affect. Only a scan that truly reads every file of the repository goes
	// in the root package, which nearly every landing reruns: keep it cheap.
	{Name: "repo-scans", Kind: GoModule, Path: "src/daemon/reposcans", Rules: true,
		Reuse: &Reuse{SourcesOnly: true, Units: map[string][]string{
			".": {"./"},
			// Every Go file. src/proto/ is whole, since the keys read its
			// generated code by symbol while childwalk reads its getters.
			"goscans": GoTrees,
			// Each suite's go.mod, the Vitest suites' sources, the scripts and
			// elisp the lint gates read, and every system's integration tests.
			"selection": append([]string{
				"src/sidecar/claude/go.mod", "src/logging/go/go.mod", "src/shim/lock/go.mod",
				"src/store/go.mod", "src/sockethold/go.mod", "src/shim/vendor-holder/go.mod",
				"src/daemon/go.mod", "src/daemon/reposcans/go.mod", "tests/e2e/go.mod", "tests/e2e/kit/go.mod", "src/shared/go.mod",
				"src/services/chessboard/go.mod", "src/services/learn/go.mod", "src/services/login/go.mod", "src/services/news-digest/go.mod",
				"src/services/resources/go.mod", "src/services/watcher/go.mod", "src/services/wifi/go.mod",
				"src/emacs/lisp/testsupport/fakedaemon/go.mod", "src/proto/helpers/go/go.mod", "tools/test/runner/go.mod", "tools/test/service/go.mod",
				"src/webapp/src/", "src/webapp/test/", "src/shim/claude/src/", "src/shim/claude/test/", "src/emacs/lisp/",
				"src/daemon/integration/", "src/sidecar/claude/integration/", "src/store/integration/",
			}, ShellcheckRoots...),
			// The files that restate one fact, each held to the others.
			"agreements": {
				"src/logging/go/retention.go", "tools/diagnose/logs-reader.go", "src/emacs/lisp/core.el", "src/emacs/doom/app/zettel/adapter-ui.el",
				"src/services/resources/AGENTS.md", "src/services/resources/internal/storagesweep/sweep.go", "src/services/resources/internal/storagesweep/buildcache.go",
				"src/services/resources/internal/storagesweep/growth.go",
				"src/services/resources/internal/worktreereap/reaper.go", "skills/zettel-runtime/SKILL.md", "skills/zettel-workspaces/",
				"src/proto/src/zettel/v1/endpoint_prune_storage.proto", "src/proto/src/zettel/v1/endpoint_reap_worktrees.proto",
				"src/metrics/store.json", "src/metrics/requirements.json", "src/metrics/scrape.yml",
			},
			// Emacs's decoders, held to the schema the package links, and the
			// file its helpers find the repository's root by.
			"wiredecoders": {"src/emacs/lisp/", "src/daemon/go.mod"},
			// The daemon's sources, the briefs the merge queue's rule
			// loads, the local modules `go list` resolves for the
			// service-isolation rule, and the test runner's reader of the
			// Emacs app, which one rule holds to the shared parse.
			"daemonrules":         {"tools/test/runner/internal/reuse/", "src/daemon/", "src/services/", "src/shared/", "harness/prompts/", "src/proto/gen/go/", "src/proto/helpers/go/", "src/logging/go/", "src/tree-sitter-tldr/"},
			"internal/sourcescan": {"src/daemon/"},
			// The scans of every file of the checkout that were each a shell
			// harness's, one of them asking which values are this machine's
			// user's own, and reading the generated code's text for them.
			"checkoutscans": {"./"},
		}, HostFacts: map[string][]HostFact{
			"checkoutscans": {{Name: "the user's personal values",
				Command: []string{"node", "tools/lint/check-personal-values.mjs", "--host-digest"},
				Env:     []string{"CAPTURE_PERSONAL_NAMES", "CAPTURE_PERSONAL_EMAILS"}}},
		}, BindingBytes: []string{"checkoutscans"},
			// The two that read every file of the checkout, and the rules over the
			// briefs and the workspaces skill's runbooks.
			Markdown: map[string][]string{".": {"./"}, "checkoutscans": {"./"}, "daemonrules": {"harness/prompts/"}, "agreements": {"skills/zettel-workspaces/"}}}},
	// BATCHED LARGER THAN THE DEFAULT. Nearly every gate starts every one of its
	// batches, since a change to a module many files import touches a file of
	// each, and a process whose files' tests took 52ms still cost 2.9 CPU-seconds
	// (2026-12-24).
	{Name: "webapp", Kind: Vitest, Path: "src/webapp", IntegrationConfig: "vitest.integration.config.ts",
		Batch: &Batching{Max: 72, Min: 24},
		// What a file imports, or names by a URL, from inside the package or out,
		// is its import graph: the vocabulary's files and the glyph pictures
		// among them.
		Reuse: &Reuse{
			// THE BUILT DIST IS AN OUTPUT, built from the hashed sources (by
			// tools/build/build-frontend.sh) and read by no webapp test. Hashed, a run
			// that rebuilt a stale dist after keying the suite refused to
			// record its green pass ("its inputs changed while it ran",
			// 2026-10-16).
			Generated: []string{"src/webapp/node_modules/", "src/webapp/.vite-cache/", "src/webapp/dist/", "src/webapp/.typecheck-cache/"},
			Units:     webappUnitInputs}},
	// THE WEBAPP'S RULE TESTS: every test that reads the webapp's own source
	// (src/, its stylesheets, the page shell, its test code) to hold it to a
	// structural rule ("no source calls X but Y", "the one maker"). Their own
	// suite, so the merge gate runs them first (Rules) without the whole
	// webapp suite; src/webapp/rules/source-reads.test.ts fails
	// a source-reading test anywhere else. They run under their own config
	// over rules/ alone, and read the package's sources, tests, rules and page
	// shell as data.
	{Name: "webapp-rules", Kind: Vitest, Path: "src/webapp", VitestConfig: "vitest.rules.config.ts", VitestDir: "rules/", Rules: true, Lint: true,
		// One batch: every file reads what the suite declares below, so any webapp
		// edit reruns them all and cutting them by area saves no rerun.
		Batch: &Batching{Max: 400, Min: 400},
		Reuse: &Reuse{Inputs: []string{
			"src/webapp/src/", "src/webapp/test/", "src/webapp/rules/", "src/webapp/index.html", "src/webapp/app-layers.ts",
			// The vocabulary and the glyph pictures the rules and the tests they
			// scan read as data. The
			// vocabulary stays whole here: the lint takes an import it may not
			// read for one of type any, and says nothing.
			"src/proto/vocab/", "assets/",
			// The lint (webapp-rules:lint, src/webapp/bin/lint.mjs) covers the whole
			// package under its flat config and typed program: the config,
			// the tsconfig, the package files, the root-level scripts and
			// configs it lints, and the generated protobuf code and shared
			// logging package the program imports.
			"src/webapp/eslint.config.js", "src/webapp/tsconfig.json", "src/webapp/package.json", "src/webapp/package-lock.json",
			"src/webapp/bin/", "src/webapp/knip.json", "src/webapp/vite-cache.ts", "src/webapp/protobuf-runtime-aliases.ts", "src/webapp/vite.config.ts",
			"src/webapp/vitest.config.ts", "src/webapp/vitest.integration.config.ts", "src/webapp/vitest.rules.config.ts",
			"src/webapp/vitest.webapp-layer.config.ts", "src/webapp/vitest.webkit.config.ts",
			"src/proto/gen/ts/", "src/proto/ts/", "src/logging/ts/",
		}, Generated: []string{"src/webapp/node_modules/", "src/webapp/.vite-cache/", "src/webapp/dist/", "src/webapp/.lint-cache/"},
			// The scripts the lint's npm hook runs. A declared file's directory is
			// listed, so declared for every file they reran them all for any
			// script added to bin/.
			Units: map[string][]string{"lint": {
				"tools/build/ensure-deps.sh", "tools/lib/lib-node-store.sh", "tools/lib/lib-home.sh", "tools/lib/lib-bounded.sh", "tools/test/background.sh", "tools/test/require-background.mjs",
			}}}},
	// THE WEBAPP'S REAL-WEBKIT TESTS: what jsdom cannot lay out, run in the
	// Playwright WebKit build the webapp's pinned playwright-core launches (the
	// playwright-webkit requirement). A file names the page module it bundles,
	// the stylesheets it lays out over and the pictures it reads through
	// `new URL(..., import.meta.url)`, so its import graph holds everything it
	// draws (ImportGraph), and an edit to a source it does not draw reruns
	// nothing. Until 2026-12-24 each declared the whole of src/webapp/src/ and
	// src/webapp/test/, and all 44 reran on any change to either. Its files are one
	// batch: each process launches a WebKit and bundles the pages its files
	// share, and reuse is per file whatever the batch.
	{Name: "webapp-webkit", Kind: Vitest, Path: "src/webapp", VitestConfig: "vitest.webkit.config.ts", VitestDir: "test/webkit/",
		Batch: &Batching{Max: 200, Min: 200},
		Reuse: &Reuse{Generated: []string{"src/webapp/node_modules/", "src/webapp/.vite-cache/", "src/webapp/dist/"}}},
	// The shim's integration files spawn its bundle, its lock helper and its
	// vendor holder (dist/main.js, dist/shim-lock, dist/vendor-holder):
	// `build:integration` builds all three, as
	// `npm run test:integration` always has. The bundle is compiled from
	// build.mjs's entry src/main.ts, so each integration file reads both
	// graphs (IntegrationEntries), and build.mjs reads the carry's shape
	// through scripts/carry-shape.mjs; each helper is an input of the one
	// file that runs it (shimUnitInputs).
	{Name: "shim", Kind: Vitest, Path: "src/shim/claude", IntegrationConfig: "vitest.integration.config.ts",
		// Without the deps' check of `pretest:integration`: the runner made
		// them satisfy the lockfile when it listed the suite's files.
		IntegrationBuild:   []string{"npm", "run", "build:integration"},
		IntegrationEntries: []string{"test/integration-support/build-hosted-shim.mjs", "src/main.ts"},
		// Its unit files share one module graph per process, so what a batch
		// adds is a process start and one loading of that graph: about 2.4 of
		// the 3.4 CPU-seconds a batch of 19 files cost (2026-12-23).
		Batch: &Batching{Max: 256, Min: 64},
		// What a file imports, or names by a URL, is its import graph: the
		// vocabulary's files and the shared testdata among them. The metaprompt,
		// and the helpers the integration build compiles, are declared under the
		// files that read them, so the build, which reads them all, is confined
		// to every file's (SuiteInputs).
		Reuse: &Reuse{Generated: []string{"src/shim/claude/node_modules/", "src/shim/claude/.vite-cache/", "src/shim/claude/dist/", "src/shim/claude/.typecheck-cache/"},
			// knip takes package.json's "main", dist/main.js, back to its source
			// by the tsconfig's outDir and rootDir. The rootDir is the checkout,
			// so it looks for that source at the checkout's root.
			// The last two are the layout resolver's, which looks for its file
			// upward from the module that asks and finds it at the root.
			Lookups: []string{"main.js", "main.mjs", "main.cjs", "main.jsx", "main.ts", "main.tsx", "main.mts", "main.cts",
				"src/shim/claude/src/.zettel/layout.json", "src/shim/claude/test/.zettel/layout.json"},
			Units: shimUnitInputs}},
	// Its check-generated runs the host's one protoc-gen-swift
	// (tools/build/swift-store.sh), which stands outside every checkout and is built
	// from the launcher's package. The key holds all that names the copy: the
	// two pins, the script, and the Swift version and SDK (the runner's keyed
	// tools).
	{Name: "proto", Kind: Script, Path: "src/proto/scripts/test-validate.sh",
		// It holds the committed bindings to the bytes the generators write,
		// so its key holds their bytes. The generators are the packages its two
		// lockfiles pin, installed and built by the run (Generated), with
		// protoc and the Go ones among the runner's keyed tools. Its isolation
		// check runs on the contract alone here (I8): that no source outside
		// the shim imports the store's half (I7) is repo-scans' checkoutscans.
		// Its Makefile names the scripts it runs, so all of src/proto/scripts/ is
		// declared; of bin/ it reads the priority helper and the store's three.
		Reuse: &Reuse{Inputs: []string{
			"tools/test/background.sh", "tools/build/swift-store.sh", "tools/lib/lib-home.sh", "tools/lib/lib-bounded.sh", "src/proto/scripts/", "src/proto/Makefile", "src/proto/package.json", "src/proto/package-lock.json", "src/proto/src/", "src/proto/gen/",
			"src/launcher/Package.swift", "src/launcher/Package.resolved", "src/launcher/Sources/", "src/launcher/Tests/",
		}, Generated: []string{"src/proto/node_modules/"}, BindingBytes: []string{""},
			// npm ci takes one of the first two for the lockfile, and reads
			// .npmrc for its settings. The last is the linker's, when the
			// store has no copy and the run builds it.
			Lookups: []string{"src/proto/npm-shrinkwrap.json", "src/proto/yarn.lock", "src/proto/.npmrc", swiftLinkerLookup}}},
	// The self-tests of proto's own scripts, each against fixtures and stubs it
	// writes itself: the isolation gate (I7, I8), the check that the committed
	// bindings are current, the generators' identity and the unary clients'
	// rewriting. Each reads the script it names, not the contract.
	{Name: "conversation-isolation-harness", Kind: Script, Path: "src/proto/scripts/test-check-conversation-isolation.sh",
		Reuse: scripts(protoScripts, "tools/test/background.sh")},
	{Name: "check-generated-harness", Kind: Script, Path: "src/proto/scripts/test-check-generated.sh",
		Reuse: scripts(protoScripts, "tools/test/background.sh", "src/proto/Makefile", "src/proto/package.json", "src/proto/package-lock.json")},
	{Name: "generator-id-harness", Kind: Script, Path: "src/proto/scripts/test-generator-id.sh",
		Reuse: scripts(protoScripts, "tools/test/background.sh", "src/proto/Makefile")},
	{Name: "carry-unary-clients-harness", Kind: Script, Path: "src/proto/scripts/test-carry-unary-clients.sh",
		Reuse: scripts(protoScripts, "tools/test/background.sh")},
	// The istanbul honesty probes (tools/test/coverage-honesty.mjs): whether each
	// package's per-file coverage numbers are still a measurement. They run
	// only in a coverage run, the one place those numbers are produced.
	{Name: "webapp-coverage-honesty", Kind: Script, Path: "tools/test/coverage-honesty.sh", Args: []string{"src/webapp"}, Runs: RunsInCoverage, NeverReused: onlyInCoverage},
	{Name: "shim-coverage-honesty", Kind: Script, Path: "tools/test/coverage-honesty.sh", Args: []string{"src/shim/claude"}, Runs: RunsInCoverage, NeverReused: onlyInCoverage},
	// The e2e perf phase (tests/e2e/PERF-SPEC.md section D4): a latency
	// measurement that needs its own run, so each mode runs only when named.
	{Name: "e2e-perf", Kind: Script, Path: "tools/test/e2e-perf.sh", Args: []string{"report"}, Runs: RunsWhenNamed, NeverReused: perfMeasurement},
	{Name: "e2e-perf-enforce", Kind: Script, Path: "tools/test/e2e-perf.sh", Args: []string{"enforce"}, Runs: RunsWhenNamed, NeverReused: perfMeasurement},
	{Name: "e2e-perf-baseline", Kind: Script, Path: "tools/test/e2e-perf.sh", Args: []string{"baseline"}, Runs: RunsWhenNamed, NeverReused: perfMeasurement},
	// The TLDR-tree grammar: its corpus, and the committed parser checked
	// against what grammar.js generates.
	{Name: "tree-sitter-tldr", Kind: Script, Path: "src/tree-sitter-tldr/test-tree-sitter-tldr.sh",
		Reuse: &Reuse{Inputs: []string{"src/tree-sitter-tldr/", "tools/lib/", "tools/build/ensure-deps.sh", "tools/test/background.sh"}, Generated: []string{"src/tree-sitter-tldr/node_modules/"}}},
	// THE LINT GATES, each failing on any warning so none lands to
	// accumulate. The byte-compiler over src/emacs/lisp/'s and emacs/'s sources, each
	// reused on what its own compile reads (reuse.elispCompileReads):
	{Name: "byte-compile", Kind: SourceCheck, Path: "tools/lint/byte-compile.sh", Rules: true,
		Sources: &Sources{Dirs: []string{"src/emacs/lisp/", "src/emacs/init/"}, Language: Elisp}, Reuse: &Reuse{}},
	// The same compiler over what src/emacs/lisp/loader.el loads: the modules compiled as
	// the editor has them compiled, then loaded, compiled, in its order. One
	// unit, since the load reads them all, with the vocabularies and the
	// metaprompt they read as they load. What compiled clean is kept, since a
	// landing changes few of the 97 modules. Its width is for the run that finds
	// little kept: two compile at once.
	{Name: "compiled-modules", Kind: Script, Path: "tools/lint/compiled-modules.sh", Rules: true, Slots: 2, Keeps: "test-elisp-cache",
		Reuse: harness("tools/lint/byte-compile.sh", "tools/lint/compiled-modules.el", "src/emacs/lisp/", "src/proto/vocab/", "harness/metaprompt/base.md", ".zettel/layout.json")},
	// shellcheck over every shell script of the module and of the
	// repository's hooks, .claude scripts and bin/, each reused on itself and
	// what it sources (reuse.shellReads). They lie in exactly the roots
	// `tools/lint/shellcheck.sh --roots` prints (ShellcheckRoots, which
	// src/daemon/reposcans holds to the script).
	{Name: "shellcheck", Kind: SourceCheck, Path: "tools/lint/shellcheck.sh", Harness: true, Rules: true,
		Sources: &Sources{Dirs: ShellcheckRoots, Language: Shell},
		Reuse:   &Reuse{}},
	// The density report over every system's logging calls, which fails when a
	// system that must log makes no call. Its cases, on fixtures, are
	// logging-density-harness, which reads none of these sources.
	{Name: "logging-density", Kind: Script, Path: "tools/lint/test-report-logging-density.sh", Args: []string{"repository"}, Reuse: scripts(moduleScripts, loggingDensityInputs...)},
	// THE E2E HARNESS and its tests: the world every scenario builds
	// (stack), its scenario runner, its pure helpers, and the scans of the
	// e2e package's sources. Its own module, which the e2e module replaces,
	// so its tests run per package and are reused, where in the e2e suite
	// they ran in every run that selected it.
	{Name: "e2e-kit", Kind: GoModule, Path: "tests/e2e/kit",
		// THE WORLD'S OWN TESTS (stack) run the e2e suite's TestMain shape,
		// harness.MainAt, which takes the daemon and its fakes from the
		// run's programs rather than building them; the rest are the
		// programs a world spawns.
		Programs: map[string][]string{"stack": {"zettel", "fakeshim", "git", "shim-store", "shim-claude-sidecar", "shim-lock", "learn", "zettel-tests", "zettel-wifi", "zettel-login", "zettel-chessboard", "zettel-newsdigest", "zettel-resources"}},
		Reuse: &Reuse{Units: map[string][]string{
			// The webapp layer's boot budget is held to its driver's, and its
			// coverage report to the one the layer's config writes.
			".": {"src/webapp/test/webapp-layer/drive.ts", "src/webapp/vitest.webapp-layer.config.ts"},
			// The world's layout is the e2e package's, and it checks each
			// system's tree is where it says (a file in each stands for its
			// directory).
			// The World its helpers' tests share boots a daemon.
			"stack": append([]string{"tests/e2e/", "src/shim/claude/package.json", "src/store/go.mod",
				"src/sidecar/claude/go.mod", "src/daemon/go.mod"}, bootedDaemonInputs...),
			// The scans read the e2e package's sources, and the scenario matrix
			// the mocked vendor's scenarios, their goldens and the webapp
			// layer's areas it summarizes.
			// Its retired steps' and seam families' pins name tests of the shim's,
			// the daemon's and the sidecar's, which it checks exist, in whichever
			// package proves each.
			"scans": {"tests/e2e/", "tests/testdata/scenario-goldens/", "src/shim/claude/src/fake/",
				"src/shim/claude/AGENTS.md", "src/webapp/test/webapp-layer/",
				"src/daemon/cmd/zettel/", "src/daemon/integration/", "src/daemon/internal/", "src/services/", "src/shared/",
				"src/sidecar/claude/internal/", "src/shim/claude/test/",
				"tests/e2e/SCENARIO-MATRIX.md"},
		}, Markdown: map[string][]string{"stack": {"harness/prompts/"}}}},
	{Name: "e2e", Kind: E2E, Path: "tests/e2e", TestParallel: map[string]Parallel{".": {Tests: 8, Slots: 2}}, VetTags: []string{"perf"},
		Programs: map[string][]string{".": {"zettel", "fakeshim", "git", "shim-store", "shim-claude-sidecar", "shim-lock", "learn", "zettel-tests", "zettel-wifi", "zettel-login", "zettel-chessboard", "zettel-newsdigest", "zettel-resources"}},
		// THE WHOLE SUITE IS ONE REUSE UNIT, keyed on the build graphs of the
		// e2e module and of its Programs, and on what its worlds read beyond
		// them. What the shim bundle and the webapp layer are built from is
		// declared here, never their built output, which the suite builds
		// itself (the bundle into its own temp directory).
		Reuse: &Reuse{Inputs: e2eInputs,
			// The scripts and configs the suite hands to node, by what each
			// imports: the shim's bundle build, the webapp's own config, and
			// the webapp layer's vitest run with its tests and setup.
			Imports: []string{"src/shim/claude/build.mjs", "src/webapp/vite.config.ts", "src/webapp/vitest.webapp-layer.config.ts",
				"src/webapp/test/webapp-layer/", "src/webapp/test/setup-shared-integration.ts"}, Generated: []string{
				"src/shim/claude/node_modules/", "src/webapp/node_modules/", "src/webapp/.vite-cache/",
			},
			// The briefs a booted daemon reads.
			Markdown: map[string][]string{"": {"harness/prompts/"}}}},
}

// ShellcheckRoots are the directories the shellcheck suite's script walks for
// shell scripts: `tools/lint/shellcheck.sh --roots`, spelled as Suite.Path is.
var ShellcheckRoots = []string{
	"bin/", "tools/", "src/emacs/", "src/proto/scripts/", "skills/", "src/tree-sitter-tldr/", "wifi-helper/", "src/services/wifi/helper/",
	"src/shim/claude/test/integration-support/", ".githooks/", ".claude/",
}

// GoTrees are the directories that hold every Go file of the repository, which
// the scans of every Go file walk (src/daemon/reposcans/goscans), spelled as
// Suite.Path is. src/daemon/reposcans fails when a Go file lies outside them.
var GoTrees = []string{
	"src/daemon/", "src/sidecar/claude/", "src/logging/", "src/shim/lock/", "src/store/",
	"src/sockethold/", "src/shim/vendor-holder/", "tests/e2e/", "src/emacs/lisp/testsupport/", "src/proto/", "tools/",
	"src/tree-sitter-tldr/", "src/services/", "src/shared/",
}

// harness is a script suite's declaration: its one unit, the whole suite,
// reads its script and paths.
func harness(paths ...string) *Reuse { return &Reuse{Inputs: paths} }

// scripts is the Reuse of a script suite whose scripts come from DIRS
// (Reuse.Scripts) and which reads PATHS beyond them.
func scripts(dirs []string, paths ...string) *Reuse { return &Reuse{Scripts: dirs, Inputs: paths} }

// moduleScripts is where most harnesses' scripts come from: the module's
// commands (bin/) and its scripts (tools/).
var moduleScripts = []string{"bin/", "tools/"}

// manifestInputs are what the module's own requirements manifests are, and the
// files their cases check them against: the skills they link, the hooks they
// install, the user guide's setup table and Doom's package pins.
var manifestInputs = []string{
	"requirements.json", ".zettel/layout.json",
	"src/proto/requirements.json", "src/daemon/requirements.json", "src/shim/claude/requirements.json",
	"src/shim/lock/requirements.json", "src/shim/vendor-holder/requirements.json",
	"src/store/requirements.json", "src/sidecar/claude/requirements.json",
	"src/services/learn/requirements.json", "tools/test/service/requirements.json", "src/webapp/requirements.json", "tests/e2e/requirements.json",
	"src/emacs/lisp/requirements.json", "src/metrics/requirements.json", "src/launcher/requirements.json",
	"docs/user/USER-GUIDE.md", ".githooks/", "skills/", "skills/zettel-install/SKILL.md", "src/emacs/init/packages.json", "src/emacs/doom/app/zettel/packages.el",
}

// protoScripts is where proto's self-tests' scripts come from.
var protoScripts = []string{"src/proto/scripts/"}

// fakeGitScripts are the script directories a harness built on
// tools/lib/lib-fake-git-fixture.sh or tools/lib/lib-worktrees.sh reaches: the module's
// scripts, the repository's checked-in hooks it installs into each fixture,
// and its .claude, bin and tools scripts it runs there.
var fakeGitScripts = []string{"bin/", "tools/", ".githooks/", ".claude/"}

// loggingDensityInputs are the trees the logging-density report scans: every
// system's logging calls.
var loggingDensityInputs = []string{"src/daemon/", "src/services/", "src/shared/", "src/sidecar/claude/", "src/store/", "src/logging/go/",
	"src/shim/claude/src/", "src/webapp/src/", "src/emacs/lisp/"}

// The reasons shared by several suites that are never reused.
const (
	onlyInCoverage  = "it runs only in a coverage run, which reuses nothing"
	perfMeasurement = "its verdict is a latency measurement of this run, not a function of its inputs"
)

// ComputedImports are the calls a vitest file's import graph may hold though they
// load what no scan can name: by file, and by the call as written with each run of
// white space one space, with why that is no file of the checkout the graph
// misses. reuse.ImportGraph refuses any other.
var ComputedImports = map[string]map[string]string{
	"src/webapp/src/feed/cards/chess-widget-loader.ts": {
		"import(/* @vite-ignore */ url)": "it loads the chess widget from a URL the daemon serves",
	},
	"src/webapp/test/main-boot-logger.test.ts": {
		"import(/* @vite-ignore */ fileURLToPath(new URL(specifier, import.meta.url)))": "it loads what src/main.ts imports, which the file imports too",
	},
	"src/webapp/rules/source-reads.ts": {
		"import.meta.glob(${balanced(text, (glob.index ?? 0) + glob[0].length - 1)})": "it is the text of a report on such a call, not a call",
	},
	"src/webapp/test/switch-bench/spare.test.ts": {
		`from "/bench/spare.ts"`: "it is the text the test expects written into a page's source, not an import",
	},
	"src/shim/claude/scripts/run-smoke.mjs": {
		"import(pathToFileURL(outfile).href)": "it loads the bundle it has just written to dist/, and the test that holds the script only reads its text",
	},
	"src/shim/claude/test/build-identity.test.ts": {
		"import( `${require.resolve(\"@anthropic-ai/claude-agent-sdk\").replace(/[^/]+$/, \"\")}package.json`, { with: { type: \"json\" } } )": "it loads an installed package's manifest",
		"real(id)": "it hands on what the module under test asks for, which only resolves a package",
	},
	"src/shim/claude/test/build-options.test.ts": {
		"import(outfile)": "it loads a bundle it wrote to a temporary directory",
	},
	"src/shim/claude/test/worker-hygiene.test.ts": {
		"import(otherGraph)": "it loads again a module it imports by name",
	},
	"src/shim/claude/test/integration-support/hosted-shim.ts": {
		"nodeRequire(path.join(HOSTED, \"shared.cjs\"))": "it loads what the integration build compiled, whose entries every integration file is keyed on",
		"nodeRequire(id)": "it loads node's built-in modules alone",
	},
	// The shim's tests of the redundancy measurement's own scripts import these.
	"tools/test/runner/internal/redundancy/vitestmeasure/js/room.mjs": {
		"require(`node:${name}`)": "it loads node's built-in modules",
	},
	"tools/test/runner/internal/redundancy/vitestmeasure/js/packages.mjs": {
		"createRequire(from)(specifier)": "it asks again for a module that was required, and loads none",
	},
}

// webappUnitInputs is what each webapp test file reads beyond its import
// graph, found by running every file confined to its graph (2026-11-11) and
// declaring each read it was refused. The scans over the webapp's sources and
// tests are rules, run by webapp-rules (rules/source-reads.test.ts keeps
// them out of test/), so a webapp test reads only the page it boots from and
// the build its vite config check makes.
var webappUnitInputs = func() map[string][]string {
	out := map[string][]string{}
	// The page the app boots from.
	for _, f := range []string{
		"test/integration/bubble-selection.integration.test.ts", "test/integration/client-log.integration.test.ts",
		"test/integration/composer.integration.test.ts", "test/integration/failures.integration.test.ts",
		"test/integration/feed-click-hold.integration.test.ts", "test/integration/feed-kinds.integration.test.ts",
		"test/integration/feed-routing.integration.test.ts", "test/integration/feed-tail.integration.test.ts",
		"test/integration/footer.integration.test.ts", "test/integration/held.integration.test.ts",
		"test/integration/lifecycle.integration.test.ts", "test/integration/merge-queue-offer.integration.test.ts",
		"test/integration/news-digest.integration.test.ts", "test/integration/page-mux.integration.test.ts",
		"test/integration/refusals.integration.test.ts", "test/integration/sidebar.integration.test.ts",
		"test/integration/streams.integration.test.ts", "test/integration/topbar.integration.test.ts",
		"test/main.test.ts",
	} {
		out[f] = []string{"src/webapp/index.html"}
	}
	// The vite config's own check builds from the page, as does the
	// integration harness's self check.
	for _, f := range []string{"test/vite-config.test.ts", "test/integration/harness.self.test.ts"} {
		out[f] = append(out[f], "src/webapp/index.html")
	}
	// The vite config's check builds the app from the page's entry, with the
	// vocabulary and the pictures the app's sources import.
	out["test/vite-config.test.ts"] = append(out["test/vite-config.test.ts"], "src/webapp/src/", "assets/", "src/proto/vocab/", "src/proto/gen/ts/", "src/proto/ts/", "src/logging/ts/")
	return out
}()

// shimUnitInputs is what each shim test file reads beyond its import graph,
// found by running every file confined to its graph (2026-11-11) and
// declaring each read it was refused.
var shimUnitInputs = func() map[string][]string {
	const shim = "src/shim/claude/"
	src, captures, tests := shim+"src/", shim+"testdata/captures/", shim+"test/"
	standIn := shim + "test/integration-support/shim-lock-stand-in.sh"
	out := map[string][]string{
		// The directories its tsconfig includes beside the package. tsc takes
		// one it may not list for an empty one.
		"typecheck": {"src/proto/gen/ts/", "src/logging/ts/"},
		// Its fake git builds its model.
		"scripts/capture/capture.test.mjs":             {shim + "scripts/capture/prompts.json", shim + "scripts/capture/mcp-echo.mjs", "tools/test/fake-git.sh", "tools/test/fake-git.go"},
		"test/build-options.test.ts":                   {shim + "build.mjs", shim + "test/fakes/build-store-server.mjs"},
		"test/convert/place.test.ts":                   {src + "convert/"},
		"test/integration-support/detach-gate.test.ts": {shim + "test/integration/"},
		// It starts a worker of the redundancy measurement over a package of its
		// own, whose vitest reads the measurement's scripts and that package.
		"test/integration/redundancy-worker.test.ts": {"tools/test/runner/internal/redundancy/vitestmeasure/js/", shim + "test/redundancy/fixture/", "tools/build/vite-server.mjs"},
		// It asks the oracle the measurement is held to, over the same package.
		"test/integration/redundancy-oracle.test.ts": {"tools/test/runner/internal/redundancy/vitestmeasure/js/", "tools/test/runner/internal/redundancy/vitestmeasure/validate/", shim + "test/redundancy/fixture/", "tools/build/vite-server.mjs"},
		// The measurement's plugin hashes every script it stands beside.
		"test/redundancy/plugin.test.mjs": {"tools/test/runner/internal/redundancy/vitestmeasure/js/"},
		"test/store/stub-client.test.ts":  {shim + "test/store/"},
		// It bundles the fake store's process entry, with the shim's bundle
		// options, in a child node: the bundle reads the entry's whole graph.
		"test/fakes/store-server-main.test.ts": {shim + "test/fakes/", src, shim + "build-options.mjs", "src/proto/gen/ts/", "src/proto/ts/",
			"src/logging/ts/"},
	}
	// The source scans, each over the shim's own sources.
	for _, f := range []string{"test/convert/detached.test.ts", "test/convert/effort.test.ts",
		"test/log-classification.test.ts", "test/store/update-entry.test.ts", "test/vendor-guard.test.ts",
		"test/engine/serial-probe.test.ts", "test/engine/side-query.test.ts", "test/engine/vendor-probe.test.ts"} {
		out[f] = []string{src}
	}
	// The scans over the shim's own tests.
	for _, f := range []string{"test/files-under.test.ts", "test/log-records.test.ts", "test/service/requests.test.ts",
		"test/until-pushed.test.ts", "test/vendor-transcript.test.ts", "test/waiters.test.ts"} {
		out[f] = []string{tests}
	}
	// The rules about the sources they name.
	out["test/store/answered-lookup.test.ts"] = []string{src + "store/"}
	out["test/convert/model-catalog.test.ts"] = []string{src + "engine/session.ts"}
	out["test/replace-file.test.ts"] = []string{src + "trust.ts", src + "sdk/held-child.ts", src + "engine/identity.ts",
		src + "engine/carry.ts", src + "engine/transcript-rewrite.ts"}
	// The temp-directory rule's scan covers the tests and the capture
	// scripts; the vendor-path scan covers the sources and the tests.
	out["test/temp-dir.test.ts"] = []string{tests, shim + "scripts/"}
	out["test/engine/vendor-paths.test.ts"] = []string{src, tests}
	// The recorded vendor streams, read as data.
	for _, f := range []string{"test/convert/fold.test.ts", "test/convert/goldens/fixtures.test.ts", "test/convert/goldens/invariants.test.ts",
		"test/convert/goldens/record-plane.test.ts", "test/convert/goldens/scenarios.test.ts", "test/convert/goldens/harness.test.ts",
		"test/fake/golden-conformance.test.ts"} {
		out[f] = []string{captures}
	}
	// It holds the captures to the manifest that lists them.
	out["test/convert/goldens/fixtures.test.ts"] = append(out["test/convert/goldens/fixtures.test.ts"], captures+"MANIFEST.md")
	// The engine's tests that read one recorded vendor stream each.
	out["test/engine/subagent-output.test.ts"] = []string{captures + "subagent-sync-nested-activity/"}
	out["test/engine/vendor-spend.test.ts"] = []string{captures + "write-created-and-updated/stream.jsonl"}
	// The metaprompts, by the test that reads the committed files back.
	// The layout file says where each stands, so whoever reads one reads it too.
	composed := append([]string{".zettel/layout.json"}, metapromptFiles...)
	out["test/metaprompt.test.ts"] = composed
	// The resolver's contract test resolves this checkout's own layout file.
	out["test/layout.test.ts"] = []string{".zettel/layout.json"}
	// The integration files that start a shim, which composes each session's
	// metaprompt from the files and takes its lock through the helper's stand-in.
	for _, f := range []string{"test/integration/detached.test.ts", "test/integration/process.test.ts", "test/integration/record.test.ts",
		"test/integration/session.test.ts", "test/integration/transport.test.ts", "test/integration/turn.test.ts",
		"test/integration/gate.test.ts", "test/integration/task-board.test.ts", "test/integration/hosted-shim.test.ts",
		"test/integration/scenario-frames.test.ts"} {
		out[f] = append([]string{standIn}, composed...)
	}
	// The files that run a helper the integration build compiles from its own
	// module and the logging module it imports. The module that names a helper
	// names both (test/integration-support/helper-binary.ts), so any file that
	// comes to run it is keyed on them. The build reads them by these entries.
	const logging = "src/logging/go/"
	out["test/integration/process.test.ts"] = append(out["test/integration/process.test.ts"], "src/shim/lock/", logging)
	out["test/integration/held-child.test.ts"] = []string{"src/shim/vendor-holder/", logging}
	return out
}()

// sharedUnitInputs is what each shared package reads beyond its build graph.
var sharedUnitInputs = map[string][]string{
	// The briefs, read as data.
	"prompts": {"harness/prompts/"},
	// The vocabulary, read as data.
	"dlog": {"src/proto/vocab/"},
	// The layout resolver's contract, and this checkout's own layout file.
	"layout":            {"src/proto/vocab/layout.json", ".zettel/layout.json"},
	"layout/layouttest": {".zettel/layout.json"},
	// gitclient pins the markers the merge queue's hook spells.
	"gitclient": {".githooks/reference-transaction"},
}

// daemonUnitInputs is what each daemon package reads beyond its build graph,
// found by running every package confined to its build graph alone
// (2026-11-10, the integration pass 2026-11-11) and declaring each read it was
// refused.
var daemonUnitInputs = map[string][]string{
	// No daemon package reads the daemon's own sources: every rule test that
	// does lives in reposcans (src/daemon/reposcans/daemonrules), whose
	// TestNoDaemonCodeOutsideReposcansReadsGoSource fails one anywhere else.

	// The briefs, read as data.
	"internal/classifierupdate": {"harness/prompts/"},
	"internal/gather":           {"harness/prompts/"},
	"internal/prompthandler":    {"harness/prompts/"},
	"internal/desktopnotify":    {"harness/prompts/"},
	"internal/merge":            {"harness/prompts/"},
	"internal/mergenotice":      {"harness/prompts/"},
	"internal/namingdigest":     {"harness/prompts/"},
	"internal/retarget":         {"harness/prompts/"},
	"internal/revision":         {"harness/prompts/"},
	"internal/wssummary":        {"harness/prompts/"},
	"internal/resolve/feed":     {"harness/prompts/"},
	"internal/workspace":        {"harness/prompts/"},
	// The vocabulary, read as data.
	"internal/buildid":         {"src/proto/vocab/"},
	"internal/deploy":          {"src/proto/vocab/staged-build.json", "src/daemon/requirements.json"},
	"internal/paint":           {"src/proto/vocab/"},
	"internal/resolve/footer":  {"src/proto/vocab/"},
	"internal/resolve/sidebar": {"src/proto/vocab/"},
	"internal/runtimemetrics":  {"src/proto/vocab/"},
	// The in-process scenario goldens: the shim's recorded scenarios, read
	// back against the vocabulary their frames name.
	"internal/scenariogolden": {"tests/testdata/scenario-goldens/", "src/proto/vocab/"},
	"internal/sessionwatcher": {"src/proto/vocab/"},
	// The turn path's driver (internal/turnpath/turnpathtest) builds the real
	// views and painter from the vocabulary.
	"internal/turnpath":              {"src/proto/vocab/"},
	"internal/turnpath/turnpathtest": {"src/proto/vocab/"},
	"internal/vocab":                 {"src/proto/vocab/"},
	// The agent CLI's tests check every command a skill or a daemon brief
	// names, and that each API skill links the front door.
	// Its successor-environment test reads the real module root's requirements
	// manifest, the path paths.Checkout names.
	"cmd/zettel": {"skills/", "harness/prompts/", "bin/zettel", "requirements.json", ".zettel/layout.json"},
	// emacsapp reads the module's own requirements manifest, so the Emacs app
	// every merge gate runs is held to the manifest as it is written.
	"internal/emacsapp": {"requirements.json"},
	// lifecycleconfig pins the repository's own lifecycle config to the
	// pipeline its queue runs, and to the scripts it names.
	"internal/lifecycleconfig": {".zettel/", "tools/test/test-all.sh", "tools/deploy/deploy-landing.sh", "tools/deploy/hooks/"},
	// The harness's deploy configuration reads the briefs and the landing
	// script, and the pinned checkout copies the module's requirements
	// manifest. Its stand-in requirements script carries the shell's own rule
	// for a service's label (tools/lib/lib-home.sh).
	// Its seam probe is built in the daemon's module, whose go.mod requires each
	// of these services, so the go command reads every one's go.mod.
	"integration/harness": {"harness/prompts/", "tools/deploy/deploy-landing.sh", "tools/lib/lib-home.sh", "requirements.json",
		"src/services/chessboard/go.mod", "src/services/login/go.mod", "src/services/news-digest/go.mod",
		"src/services/watcher/go.mod", "src/services/wifi/go.mod"},
	// prose holds the daemon's parse to the old webapp parser's golden
	// answers, and to the webapp's parsed-prose fixture.
	"internal/prose": {"src/tree-sitter-tldr/tldr/test/golden/golden.json", "src/webapp/test/fixtures/"},
	// The integration pass's sources are the files its test binary and its
	// programs are compiled from (reuse.AddGoCompiled), so no other daemon
	// file is an input of it. It boots daemons, and the daemon half of every
	// mocked-vendor scenario (integration/scenariogoldens_test.go) reads the
	// shim's goldens and keeps its own feed.json beside them.
	"integration[integration]": append([]string{"src/daemon/internal/wsm/testdata/layout3.sql", "tests/testdata/scenario-goldens/"},
		bootedDaemonInputs...),
}

// bootedDaemonInputs is what a daemon that src/daemon/integration/harness boots
// reads of the checkout, and the harness for it: the briefs, the vocabulary,
// the skills, the repository's lifecycle config with the scripts and the hook
// it names, the service label's rule (tools/lib/lib-home.sh), and the module's
// requirements manifest (requireManifest), which the pinned checkout links in.
var bootedDaemonInputs = []string{
	"harness/prompts/", "src/proto/vocab/", "skills/", "bin/zettel",
	".githooks/reference-transaction", ".zettel/", "tools/test/test-all.sh", "tools/deploy/deploy-landing.sh", "tools/lib/lib-home.sh",
	"tools/deploy/hooks/", "requirements.json",
}

// e2eInputs is what the e2e suite's worlds read beyond its build graphs and
// its Imports (the build scripts and configs, with what they import), found by running the suite confined to them and declaring each read it was
// refused.
var e2eInputs = append([]string{
	"tests/e2e/",
	// The shim the worlds spawn, bundled from its sources.
	"src/shim/claude/src/",
	"src/shim/claude/protobuf-runtime-aliases.ts", "src/shim/claude/package.json",
	"src/shim/claude/package-lock.json", "src/shim/claude/tsconfig.json",
	// The webapp layer: the real app under its own vitest config.
	"src/webapp/src/", "src/webapp/test/webapp-layer/", "src/webapp/test/setup-shared-integration.ts", "src/webapp/index.html",
	"src/webapp/package.json", "src/webapp/package-lock.json", "src/webapp/tsconfig.json",
	"src/proto/gen/ts/", "src/proto/ts/", "src/logging/ts/", "src/proto/vocab/", "assets/",
	// What a booted daemon and its sessions read: the briefs, the skills, the
	// vocabulary, the manifest and the repository's lifecycle and hooks.
	"harness/prompts/", "skills/", "requirements.json", "tests/testdata/", ".zettel/", ".githooks/reference-transaction",
	// The scripts the worlds and the webapp layer run.
	"bin/zettel", "tools/test/test-all.sh", "tools/deploy/deploy-landing.sh", "tools/deploy/hooks/",
	"tools/test/ensure-e2e-deps.sh", "tools/build/ensure-deps.sh", "tools/lib/lib-node-store.sh", "tools/lib/lib-home.sh", "tools/lib/lib-bounded.sh", "tools/test/background.sh",
	"tools/test/fake-git.sh", "tools/test/fake-git.go",
}, metapromptFiles...)

// metapromptFiles are every metaprompt file the shim composes a session's
// metaprompt from (src/shim/claude/src/metaprompt.ts): a test reads each
// back, so each is an input of the shim's files that read them (shimUnitInputs)
// and a region every run reads.
var metapromptFiles = []string{"harness/metaprompt/base.md", "harness/metaprompt/merge-queue.md", "harness/metaprompt/queue-bypass.md", "harness/metaprompt/lead.md"}

// AlwaysRunRegions are the parts of the repository placed as a whole rather
// than by a keyed suite's input set: chiefly what the never-reused suites
// read, such as the scripts the harnesses test. Spelled as Suite.Path is; a "/" suffix is a subtree. Every file of the
// repository is placed somewhere (a keyed suite's input set, a region here, or
// ReadByNoSuite), or the run fails its placement check: a new directory is
// unplaced until someone decides who tests it.
var AlwaysRunRegions = append([]string{
	// The module's scripts and what their harnesses read.
	"bin/", "tools/", "skills/", "src/emacs/prepare-commit-msg-emoji.sh", "assets/", "tests/testdata/",
	// The metrics store's manifest and scrape config, which the requirements
	// harness reads and installs, as it renders every service's definition
	// (src/services/AGENTS.md documents them).
	"src/metrics/",
	// The proto suite (src/proto/scripts/test-validate.sh) reads the
	// contract's sources; the keyed suites read what they import of
	// src/proto/gen through their build graph, and src/proto/vocab as declared data.
	"src/proto/",
	// The tree-sitter-tldr suite (its own script, always run) reads both
	// grammars, their generated parsers and their corpora; the daemon reads
	// tldr's binding through its build graph and the golden answers as
	// declared data.
	"src/tree-sitter-tldr/",
	// The logging module's TS half, which the Vitest suites import.
	"src/logging/",
	// The Doom module files and the init directory the ERT suite loads, the
	// metaprompts the shim suite reads, and the requirement manifest and timing
	// history the harnesses read.
	"config.el", "doctor.el", "packages.el", "src/emacs/init/", "src/emacs/doom/",
	"requirements.json", "tools/test/test_time.csv",
	// The hooks and the .claude scripts each have their harness.
	".githooks/", ".claude/",
}, metapromptFiles...)

// ReadByNoSuite are the files and subtrees no suite reads: prose, and the Wi-Fi helper app no suite builds. Each entry is reviewed: none may be broad
// enough to take in code a suite should test.
var ReadByNoSuite = []string{
	// The module's prose.
	"docs/", "AGENTS.md", "src/shim/AGENTS.md", ".gitattributes", ".gitignore",
	"CLAUDE.md", "README.md", "LICENSE", ".github/",
}

// NotSuites is every test-named script that is deliberately NOT a suite, with
// why. A test script the roster neither runs nor lists here fails
// src/daemon/reposcans' TestEveryTestScriptIsRunBySomeSuite: two harnesses ran
// nowhere in the full run until 2026-10-06, test-e2e-coverage.sh one of them,
// and nothing said so. Paths are spelled as Suite.Path is.
var NotSuites = map[string]string{
	// The scheduler itself: it runs the roster, it is not in it.
	"tools/test/test-all.sh": "the runner every suite runs under",
	// The forwarder at the runner's old place, temporary for the
	// reorganization, which forwarders-harness tests.
	"bin/test-all.sh": "a forwarder to the runner",
	// A container-free entry to the e2e Go suite, which the roster runs as
	// the "e2e" suite directly (Kind E2E); rostering this would run it twice.
	"tools/test/test-e2e.sh": "a manual entry to the e2e suite the roster already runs",
}

// Check refuses a roster whose reuse declarations cannot be what they say:
// a suite that declares neither its inputs (Reuse) nor why it never can be
// reused (NeverReused), or both, and a suite whose declaration both lists a
// unit's inputs and names that unit never reused. It refuses two suites
// writing one build directory (Builds) too. Every run starts with it, so an
// undeclared suite fails loudly instead of silently always running.
func Check(suites []Suite) error {
	errs := checkBuilds(suites)
	for _, s := range suites {
		never := strings.TrimSpace(s.NeverReused) != ""
		switch {
		case s.Reuse == nil && !never:
			errs = append(errs, fmt.Errorf("roster: %s declares no Reuse and no NeverReused reason: declare its inputs, or write why it can never be reused", s.Name))
		case s.Reuse != nil && s.NeverReused != "":
			errs = append(errs, fmt.Errorf("roster: %s declares both Reuse and NeverReused", s.Name))
		}
		if s.NpmDeps != "" && s.Kind != Script {
			errs = append(errs, fmt.Errorf("roster: %s declares NpmDeps, which only a Script suite may", s.Name))
		}
		if b := s.Batch; b != nil {
			switch {
			case !s.Batched() || s.Kind == SourceCheck:
				errs = append(errs, fmt.Errorf("roster: %s declares a Batch, but only a vitest or ERT suite's files are batched together", s.Name))
			case b.Max < 1 || b.Min < 1 || b.Min > b.Max:
				errs = append(errs, fmt.Errorf("roster: %s declares Batch max %d min %d: both must be at least 1, and min no more than max", s.Name, b.Max, b.Min))
			}
		}
		if s.Keeps != "" {
			switch {
			case s.Kind != Script:
				errs = append(errs, fmt.Errorf("roster: %s declares Keeps, which only a Script suite is told", s.Name))
			case s.Keeps != filepath.Base(s.Keeps) || strings.HasPrefix(s.Keeps, "."):
				errs = append(errs, fmt.Errorf("roster: %s declares Keeps %q, which is no directory name", s.Name, s.Keeps))
			}
		}
		if s.MinUnits != 0 {
			switch {
			case s.Kind != SplitScript:
				errs = append(errs, fmt.Errorf("roster: %s declares MinUnits, but only a SplitScript's groups are placed in units", s.Name))
			case s.MinUnits < 2:
				errs = append(errs, fmt.Errorf("roster: %s declares MinUnits %d: a floor is at least 2 units", s.Name, s.MinUnits))
			}
		}
		if s.ERTFiles != "" {
			if s.Kind != ERT {
				errs = append(errs, fmt.Errorf("roster: %s declares ERTFiles, but only an ERT suite's files are chosen by a glob", s.Name))
			} else if _, err := filepath.Match(s.ERTFiles, ""); err != nil {
				errs = append(errs, fmt.Errorf("roster: %s declares ERTFiles %q, which is no glob: %w", s.Name, s.ERTFiles, err))
			}
		}
		errs = append(errs, checkSources(s)...)
		errs = append(errs, checkVitestConfig(s)...)
		errs = append(errs, checkIntegrationBuild(s)...)
		if s.Reuse == nil {
			continue
		}
		errs = append(errs, checkHostFacts(s)...)
		if len(s.Reuse.Imports) > 0 && s.Kind != E2E && s.Kind != Script {
			errs = append(errs, fmt.Errorf("roster: %s declares Imports, which only a suite that is one unit reads", s.Name))
		}
		if s.Reuse.SourcesOnly && s.Kind != GoModule {
			errs = append(errs, fmt.Errorf("roster: %s declares SourcesOnly, but only a Go suite's tests are told what git ignores", s.Name))
		}
		errs = append(errs, checkMarkdown(s)...)
		var both []string
		for unit, why := range s.Reuse.Never {
			if strings.TrimSpace(why) == "" {
				errs = append(errs, fmt.Errorf("roster: %s names its unit %q never reused without a reason", s.Name, unit))
			}
			if _, ok := s.Reuse.Units[unit]; ok {
				both = append(both, unit)
			}
		}
		sort.Strings(both)
		for _, unit := range both {
			errs = append(errs, fmt.Errorf("roster: %s both declares its unit %q's inputs and names it never reused", s.Name, unit))
		}
	}
	return errors.Join(errs...)
}

// checkMarkdown refuses a Markdown declaration no unit is held to as declared: one
// for a unit the suite has not or never reuses, one that names no directory, a path
// that is no "/"-ended directory, and one named twice for the same units.
func checkMarkdown(s Suite) []error {
	var errs []error
	refuse := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("roster: "+s.Name+" "+format, args...))
	}
	units := make([]string, 0, len(s.Reuse.Markdown))
	for unit := range s.Reuse.Markdown {
		units = append(units, unit)
	}
	sort.Strings(units)
	for _, unit := range units {
		if unit != "" && s.oneUnit() {
			refuse("declares the Markdown of the unit %q, but it is one unit, named \"\"", unit)
		}
		if _, ok := s.Reuse.Never[unit]; ok {
			refuse("declares the Markdown of its unit %q, which is never reused", unit)
		}
		if len(s.Reuse.Markdown[unit]) == 0 {
			refuse("declares Markdown of its unit %q without a directory", unit)
		}
		seen := map[string]bool{}
		if unit != "" {
			for _, dir := range s.Reuse.Markdown[""] {
				seen[dir] = true
			}
		}
		for _, dir := range s.Reuse.Markdown[unit] {
			switch {
			case !strings.HasSuffix(dir, "/"):
				refuse("declares the Markdown of %q, which is no directory (end it with \"/\", or name one document among its inputs)", dir)
			case seen[dir]:
				refuse("declares the Markdown of %q for its unit %q twice", dir, unit)
			}
			seen[dir] = true
		}
	}
	return errs
}

// oneUnit reports whether the suite is one reuse unit, named "".
func (s Suite) oneUnit() bool {
	return s.Kind == Script || s.Kind == SplitScript || s.Kind == E2E
}

// checkHostFacts refuses host facts and BindingBytes no key would hold as
// declared: a batched suite's, one of a unit the suite has not or never
// reuses, and a fact without a name, without a command or named twice.
func checkHostFacts(s Suite) []error {
	var errs []error
	refuse := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("roster: "+s.Name+" "+format, args...))
	}
	if s.Batched() {
		if len(s.Reuse.BindingBytes) > 0 {
			refuse("declares BindingBytes, but a batched suite's files are keyed one by one, by the symbols each names")
		}
		if len(s.Reuse.HostFacts) > 0 {
			refuse("declares HostFacts, but a batched suite's files are keyed one by one, on no host fact")
		}
		return errs
	}
	for _, unit := range s.Reuse.BindingBytes {
		if unit != "" && s.oneUnit() {
			refuse("declares that the unit %q reads the bindings' bytes, but it is one unit, named \"\"", unit)
		}
		if _, ok := s.Reuse.Never[unit]; ok {
			refuse("declares that its unit %q, which is never reused, reads the bindings' bytes", unit)
		}
	}
	units := make([]string, 0, len(s.Reuse.HostFacts))
	for unit := range s.Reuse.HostFacts {
		units = append(units, unit)
	}
	sort.Strings(units)
	for _, unit := range units {
		if unit != "" && s.oneUnit() {
			refuse("declares host facts of the unit %q, but it is one unit, named \"\"", unit)
		}
		if _, ok := s.Reuse.Never[unit]; ok {
			refuse("declares host facts of its unit %q, which is never reused", unit)
		}
		seen := map[string]bool{}
		for _, f := range s.Reuse.HostFacts[unit] {
			switch {
			case strings.TrimSpace(f.Name) == "":
				refuse("declares a host fact of its unit %q without a name", unit)
			case len(f.Command) == 0 || f.Command[0] == "":
				refuse("declares the host fact %q without the command that prints it", f.Name)
			case seen[f.Name]:
				refuse("declares the host fact %q of its unit %q twice", f.Name, unit)
			}
			seen[f.Name] = true
		}
	}
	return errs
}

// checkVitestConfig refuses a suite's own vitest config declared on any kind
// but Vitest, one without the directory its files lie in (or that directory
// without it), a directory not "/"-ended or outside Path, and one beside an
// integration config, which runs only beside the package's ordinary config.
func checkVitestConfig(s Suite) []error {
	if s.Lint && s.VitestConfig == "" {
		return []error{fmt.Errorf("roster: %s declares Lint, but only a vitest suite with its own config runs the package's lint", s.Name)}
	}
	if s.VitestConfig == "" && s.VitestDir == "" {
		return nil
	}
	switch {
	case s.Kind != Vitest:
		return []error{fmt.Errorf("roster: %s declares VitestConfig or VitestDir, but only a vitest suite runs a vitest config", s.Name)}
	case s.VitestConfig == "" || s.VitestDir == "":
		return []error{fmt.Errorf("roster: %s declares only one of VitestConfig %q and VitestDir %q: a suite's own config names the directory its files lie in", s.Name, s.VitestConfig, s.VitestDir)}
	case !strings.HasSuffix(s.VitestDir, "/") || strings.HasPrefix(s.VitestDir, "/") || strings.HasPrefix(s.VitestDir, "../"):
		return []error{fmt.Errorf("roster: %s declares VitestDir %q, which is no \"/\"-ended directory inside its Path", s.Name, s.VitestDir)}
	case s.IntegrationConfig != "":
		return []error{fmt.Errorf("roster: %s declares both its own VitestConfig and an IntegrationConfig: an integration config runs beside the package's ordinary one", s.Name)}
	}
	return nil
}

// checkIntegrationBuild refuses an integration build without the entries it
// compiles from (or entries without it), either on any kind but Vitest or
// without an integration config, and an entry outside Path.
func checkIntegrationBuild(s Suite) []error {
	if len(s.IntegrationBuild) == 0 && len(s.IntegrationEntries) == 0 {
		return nil
	}
	switch {
	case s.Kind != Vitest:
		return []error{fmt.Errorf("roster: %s declares IntegrationBuild or IntegrationEntries, but only a vitest suite's integration files spawn a build", s.Name)}
	case s.IntegrationConfig == "":
		return []error{fmt.Errorf("roster: %s declares IntegrationBuild or IntegrationEntries without an IntegrationConfig: only integration files spawn what the build makes", s.Name)}
	case len(s.IntegrationEntries) == 0:
		return []error{fmt.Errorf("roster: %s declares an IntegrationBuild without IntegrationEntries: what the build compiles would be left out of every integration file's key", s.Name)}
	case len(s.IntegrationBuild) == 0:
		return []error{fmt.Errorf("roster: %s declares IntegrationEntries %q without an IntegrationBuild: nothing compiles them", s.Name, s.IntegrationEntries)}
	}
	var errs []error
	for _, e := range s.IntegrationEntries {
		if e == "" || strings.HasPrefix(e, "/") || strings.HasPrefix(e, "../") {
			errs = append(errs, fmt.Errorf("roster: %s declares the IntegrationEntries entry %q, which is no file inside its Path", s.Name, e))
		}
	}
	return errs
}

// DefaultVitestConfig is the config `vitest run` reads when given none: a
// vitest package's ordinary config.
const DefaultVitestConfig = "vitest.config.ts"

// UnitConfig is the vitest config a Vitest suite's unit batches run under,
// relative to Path: its own (VitestConfig), or the package's ordinary one.
func (s Suite) UnitConfig() string {
	if s.VitestConfig != "" {
		return s.VitestConfig
	}
	return DefaultVitestConfig
}

// OwnsVitestFile reports whether rel (a file relative to Path) lies in the
// suite's own directory (VitestDir), so a selection of it is the suite's.
func (s Suite) OwnsVitestFile(rel string) bool {
	return s.VitestDir != "" && strings.HasPrefix(filepath.ToSlash(rel), s.VitestDir)
}

// checkSources refuses a source check that does not say what it checks, or in
// which language, and any other suite that does.
func checkSources(s Suite) []error {
	switch {
	case s.Kind != SourceCheck && s.Sources != nil:
		return []error{fmt.Errorf("roster: %s declares Sources, which only a source check has", s.Name)}
	case s.Kind != SourceCheck:
		return nil
	case s.Sources == nil || len(s.Sources.Dirs) == 0:
		return []error{fmt.Errorf("roster: %s is a source check that declares no Sources", s.Name)}
	}
	var errs []error
	for _, dir := range s.Sources.Dirs {
		if !strings.HasSuffix(dir, "/") {
			errs = append(errs, fmt.Errorf("roster: %s declares the source directory %q, which does not end in \"/\"", s.Name, dir))
		}
	}
	if l := s.Sources.Language; l != Elisp && l != Shell {
		errs = append(errs, fmt.Errorf("roster: %s declares sources in the unknown language %d", s.Name, l))
	}
	return errs
}

// checkBuilds refuses a build directory that is not a directory ("/"-ended),
// and two suites whose build directories are one, or one inside the other.
func checkBuilds(suites []Suite) []error {
	var errs []error
	type owned struct{ suite, dir string }
	var seen []owned
	for _, s := range suites {
		for _, dir := range s.Builds {
			if !strings.HasSuffix(dir, "/") {
				errs = append(errs, fmt.Errorf("roster: %s declares the build directory %q, which does not end in \"/\"", s.Name, dir))
				continue
			}
			for _, o := range seen {
				if o.suite != s.Name && (strings.HasPrefix(dir, o.dir) || strings.HasPrefix(o.dir, dir)) {
					errs = append(errs, fmt.Errorf("roster: %s and %s both write the build directory %s (%s): a build directory is one suite's alone", o.suite, s.Name, dir, o.dir))
				}
			}
			seen = append(seen, owned{s.Name, dir})
		}
	}
	return errs
}

// Batching is the suite's batching: its own, or DefaultBatching. No source is
// checked beside another (suites.sourceCheckUnits).
func (s Suite) Batching() Batching {
	if s.Kind == SourceCheck {
		return Batching{Max: 1, Min: 1}
	}
	if s.Batch != nil {
		return *s.Batch
	}
	return DefaultBatching
}

// Batched reports whether the suite's files are cut into batches.
func (s Suite) Batched() bool {
	return s.Kind == Vitest || s.Kind == ERT || s.Kind == SourceCheck
}

// ListsItems reports whether the suite's script implements --list and --only.
func (s Suite) ListsItems() bool { return s.Kind == SplitScript || s.Kind == SourceCheck }

// RunsScript reports whether Path is one script the suite runs.
func (s Suite) RunsScript() bool {
	return s.Kind == Script || s.Kind == SplitScript || s.Kind == SourceCheck
}

// Resolve turns a roster path, relative to the repository root ROOT, into an
// absolute one. It is the one reading of the convention Suite.Path, Reuse's
// paths and the placement lists are spelled in.
func Resolve(root, p string) string {
	return filepath.Join(root, filepath.FromSlash(p))
}

// Names is the roster's names, in roster order.
func Names() []string { return namesWhere(func(Suite) bool { return true }) }

// Harnesses is the names of the suites that test the module's scripts, in
// roster order: each suite marked Harness, and each whose scripts come from
// tools/ whether marked or not (2026-12-24: thirteen harnesses of bin/ scripts
// carried no mark, so a merge changing those scripts never ran them).
func Harnesses() []string {
	return namesWhere(func(s Suite) bool { return s.Harness || s.readsScriptsOf("tools/") })
}

// ScriptReaders is the names of the suites whose scripts come from DIR
// (Reuse.Scripts), in roster order: what a change to a script there can break.
func ScriptReaders(dir string) []string {
	return namesWhere(func(s Suite) bool { return s.readsScriptsOf(dir) })
}

// readsScriptsOf reports whether the suite's scripts come from DIR.
func (s Suite) readsScriptsOf(dir string) bool {
	return s.Reuse != nil && slices.Contains(s.Reuse.Scripts, dir)
}

// namesWhere is the names of the suites KEEP holds for, in roster order.
func namesWhere(keep func(Suite) bool) []string {
	var out []string
	for _, s := range Suites {
		if keep(s) {
			out = append(out, s.Name)
		}
	}
	return out
}

// ertInputs are what every ERT file reads beyond its suite's directory: the
// data the Emacs layer reads as the shared helpers load it. What one file
// reads is that file's own (Reuse.Units).
var ertInputs = []string{"src/proto/vocab/", "assets/", "harness/metaprompt/base.md", ".zettel/layout.json"}

// RuleSuites is the names of the rule suites (Suite.Rules), in roster
// order: what a merge's gate runs first, before the rest of its suites.
func RuleSuites() []string { return namesWhere(func(s Suite) bool { return s.Rules }) }

// Lookup finds a suite by name.
func Lookup(name string) (Suite, bool) {
	for _, s := range Suites {
		if s.Name == name {
			return s, true
		}
	}
	return Suite{}, false
}
