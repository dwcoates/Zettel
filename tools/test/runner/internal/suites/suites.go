// Package suites turns each roster suite into the units the scheduler runs.
//
// EVERY UNIT IS PINNED TO ONE CORE by its own command line, because the
// scheduler's whole model is "one unit, one slot, one core":
//
//   - every Go program in every unit -- the toolchain, every test binary and
//     every system a test spawns -- runs with GOMAXPROCS=2, and the go command
//     with GOFLAGS -p=1 (one package built or tested at a time); Go test units
//     add -parallel=1. Left at its default, every one of the dozens of Go
//     processes a full run keeps alive sized itself to the WHOLE machine, and
//     their idle scheduler threads spinning against each other doubled the
//     run's total CPU. ONE P was measured too, and rejected: it serialized
//     every goroutine of the daemon, store and sidecar the e2e worlds run,
//     and e2e waits missed their bounds in every full run (3 of 3) and in an
//     e2e-only run; at two, 0 of 4. Two also keeps real parallelism in the
//     systems under test, which a single P would hide from them;
//   - vitest runs with --maxWorkers=1;
//   - Emacs is single-threaded.
//
// Two kinds of unit are wider. A Script suite the roster gives a width (Slots)
// holds that many slots, is told the number in ZETTEL_UNIT_SLOTS, and caps itself
// to exactly that many cores. A go command that builds holds BuildSlots, and a Go
// module's one build and one vet work on more packages at a time on the core
// budget (moduleWidths).
//
// The parallelism lives in the scheduler, which can see every suite at once,
// never inside a suite, which can only see itself.
//
// EVERY GO BUILD IS TRIMMED (GOFLAGS -trimpath). Without it the go command
// keys each compiled package on its absolute directory, so every worktree's
// runs cached their own copy of every package of the repository, and the
// shared build cache reached 172GB across ~100 worktrees (2026-10-24). With
// it, every worktree shares one cache entry per package. A test finds its
// files from its working directory, which is its package's directory, never
// from a compiled-in source path, which -trimpath removes.
//
// NO GO BUILD WRITES DWARF (GOFLAGS gobuild.NoDWARF), for no link of a run keeps
// it.
package suites

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"zettel/logging/zettelhome"
	"zettel/testrun/internal/gobuild"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/unitout"
	"zettel/testrun/roster"
)

// Layout is where everything is.
type Layout struct {
	// Repo is the repository root.
	Repo string
	// Work is this run's scratch directory: prebuilt binaries, coverage data.
	Work string
	// Self is the testrun binary, for the units it runs itself.
	Self string
	// Coverage adds expensive coverage instrumentation and report units.
	Coverage bool
	// DebugInfo builds every test binary and program with its DWARF debug
	// information, which the run otherwise leaves out (gobuild.NoDWARF,
	// gobuild.LinkFlags).
	DebugInfo bool
	// IgnoredList is the file naming what git ignores in the checkout
	// (testenv.WriteIgnored), handed to the tests of a suite that reads
	// sources alone (roster.Reuse.SourcesOnly).
	IgnoredList string
}

// Split is a splittable suite piece before the planner chunks it.
type Split struct {
	Group string
	Suite string
	Items []string
	Deps  []string
	// ItemDeps are the units of Deps that only some items wait for, by item;
	// every item waits for each other unit of Deps. A chunk waits for them all:
	// this is what a file's key holds of them (Planned).
	ItemDeps map[string][]string
	// OverheadCap bounds history's per-process estimate when the suite can
	// prove a tighter startup bound. Zero leaves the measured value unbounded.
	OverheadCap float64
	// MinChunks is the least number of chunks the planner cuts the split into
	// (roster.Suite.MinUnits); zero leaves the count to the planner.
	MinChunks int
	// OneThread is a group whose every chunk is one single-threaded process
	// (run.Spec.OneThread).
	OneThread bool
	// Chunk builds the spec of one chunk from its items. The chunk's unit,
	// width included, is the scheduler's (sched.Chunkable), so Chunk never
	// sets it.
	Chunk func(id string, items []string) run.Spec
	// Named builds a chunk that runs only the NAMED tests within its items,
	// for a run that asks for single tests (package selection); nil where a
	// suite's items are its finest tests (a harness's groups). What a name is
	// belongs to the suite: a Go test path (TestFoo/a_case, one per chunk), a
	// vitest full-name prefix, an ERT test symbol. NAMES are keyed by the item
	// that defines them; an item with no entry runs whole. Chunk is Named with
	// no names.
	Named func(id string, items []string, names map[string][]string) run.Spec
	// ScopesNamesPerItem says Named runs each item's names against that item
	// alone, so one chunk may hold a named item beside another named or whole
	// one (ERT's driver). Where it is false (vitest's one -t pattern, Go's one
	// -test.run path) every named item is a split of its own.
	ScopesNamesPerItem bool
	// ItemNames are the names a selection narrowed each item to (Named's
	// NAMES), nil when every item runs whole. Chunk already runs them.
	ItemNames map[string][]string
	// Prepared is a cheaper way to run chunks of whole items, nil where the
	// suite has none; UsePrepared decides per run whether it pays.
	Prepared *Prepared
	// Slots is every chunk's width; zero is one slot.
	Slots int
	// Overlap is how many of its items a chunk runs side by side; zero runs
	// them one after another.
	Overlap int
	// Package and Tags are a Go package split's package, relative to its
	// module, and the build tags it runs under; Package is "" for every other
	// split.
	Package, Tags string
}

// depsOf is what one item waits for: Deps without the units only other items
// do (ItemDeps).
func (sp Split) depsOf(item string) []string {
	others := map[string]bool{}
	for _, deps := range sp.ItemDeps {
		for _, d := range deps {
			others[d] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(sp.Deps), func(d string) bool {
		return others[d] && !slices.Contains(sp.ItemDeps[item], d)
	})
}

// Prepared is a start that several splits of a suite share: once Unit has run,
// each of their chunks starts from what it made.
type Prepared struct {
	// Unit makes the shared start. It is named here alone, never among the
	// suite's Atomic units, so a run that does not use it never holds it.
	Unit run.Spec
	// Chunk is Split.Chunk from the shared start.
	Chunk func(id string, items []string) run.Spec
}

// PreparedMin is how many splits make a shared start pay. The one there is,
// ERT's image, costs 2.3 CPU-seconds to make and spares a chunk 0.9
// (2026-12-23, on a busy host; the ratio is what decides).
const PreparedMin = 3

// UsePrepared runs a suite's whole-item splits from their shared start when
// enough of them are left to run, after selection and reuse took theirs out.
// A split narrowed to names keeps its own start: it is a targeted run's, whose
// few chunks are to begin at once.
func UsePrepared(u Units) Units {
	uses := func(sp Split) bool { return sp.Prepared != nil && sp.ItemNames == nil }
	n := 0
	for _, sp := range u.Splits {
		if uses(sp) {
			n++
		}
	}
	if n < PreparedMin {
		return u
	}
	out := u
	out.Atomic = slices.Clone(u.Atomic)
	out.Splits = slices.Clone(u.Splits)
	made := map[string]bool{}
	for i, sp := range out.Splits {
		if !uses(sp) {
			continue
		}
		if unit := sp.Prepared.Unit; !made[unit.ID] {
			made[unit.ID] = true
			out.Atomic = append(out.Atomic, unit)
		}
		out.Splits[i].Chunk = sp.Prepared.Chunk
		out.Splits[i].Deps = append(slices.Clone(sp.Deps), sp.Prepared.Unit.ID)
	}
	return out
}

// Units is everything one suite contributes.
type Units struct {
	Atomic []run.Spec
	Splits []Split
	// Programs are the shared programs (roster.Programs) the suite's units
	// run; the run builds each once (ProgramUnits).
	Programs []string
	// GoBuilds are a Go suite's module builds, already placed in Atomic over
	// the packages Atomic and Splits run (Finish).
	GoBuilds []GoBuild
	// GoVets are a Go suite's module vets, already placed in Atomic over the
	// packages whose check units Atomic holds (Finish).
	GoVets []GoVet
	// Invocations are how each unit of the WHOLE suite runs (Planned), each
	// file of a batched suite being one,
	// which a selection narrowing the units leaves whole.
	Invocations Invocations
}

// join is u's units with o's after them, every field of both. Two passes of
// one suite become one suite's units through it alone: a field a caller
// joined by hand and forgot was dropped in silence (the integration pass's
// Programs, so a run naming only daemon integration tests could not be
// planned, its chunks waiting on program units nothing had planned).
func (u Units) join(o Units) Units {
	return Units{
		Atomic:      slices.Concat(u.Atomic, o.Atomic),
		Splits:      slices.Concat(u.Splits, o.Splits),
		Programs:    slices.Concat(u.Programs, o.Programs),
		GoBuilds:    slices.Concat(u.GoBuilds, o.GoBuilds),
		GoVets:      slices.Concat(u.GoVets, o.GoVets),
		Invocations: u.Invocations.join(o.Invocations),
	}
}

// Build turns one suite into units.
func Build(l Layout, s roster.Suite) (Units, error) {
	u, err := buildKind(l, s)
	if err != nil {
		return Units{}, err
	}
	if u, err = Planned(l, s, u); err != nil {
		return Units{}, fmt.Errorf("suites: how %s runs: %w", s.Name, err)
	}
	return u, nil
}

func buildKind(l Layout, s roster.Suite) (Units, error) {
	switch s.Kind {
	case roster.Script:
		return scriptUnits(l, s)
	case roster.SplitScript:
		return splitScriptUnits(l, s)
	case roster.SourceCheck:
		return sourceCheckUnits(l, s)
	case roster.ERT:
		return ertUnits(l, s)
	case roster.GoModule:
		return goModuleUnits(l, s)
	case roster.Vitest:
		return vitestUnits(l, s)
	case roster.E2E:
		return e2eUnits(l, s)
	}
	panic(fmt.Sprintf("suites: suite %q has unknown kind %d", s.Name, s.Kind))
}

// UnitSlotsEnv tells a Script unit how many core slots it holds, which is
// how many cores it may use.
const UnitSlotsEnv = "ZETTEL_UNIT_SLOTS"

// UnitKeptEnv tells a Script unit the directory its suite keeps what it makes
// in from run to run (roster.Suite.Keeps).
const UnitKeptEnv = "ZETTEL_UNIT_KEPT"

// homeDir is the directory name of Zettel's home, which every run and checkout
// of the host shares.
func homeDir(name string) (string, error) {
	home, err := zettelhome.Resolve()
	if err != nil {
		return "", fmt.Errorf("suites: find %s, kept in Zettel's home: %w", name, err)
	}
	return home.Path(name), nil
}

// PinnedEnv is the environment every unit adds to its own: the pins the
// package comment promises, plus the GOFLAGS the caller already had.
func PinnedEnv() []string { return WidePinnedEnv(1) }

// GoDebugEnv is the GODEBUG binding every go command of a run carries: the
// caller's own settings, then goindex=0.
//
// THE GO COMMAND'S MODULE INDEX IS OFF. It stores what it read of a package's
// directory in the build cache, a failed read included: on 2026-12-23 the host
// ran out of open files for ten seconds, and until 22 cache entries were
// deleted by hand every go command of every worktree failed on that error.
// Read afresh, a failure ends with the command that met it. Measured
// 2026-12-23, three runs each: listing every daemon package with its tests
// cost 1.1 CPU-seconds with the index and 1.5 without.
func GoDebugEnv() string {
	settings := []string{"goindex=0"}
	if inherited := os.Getenv("GODEBUG"); inherited != "" {
		settings = append([]string{inherited}, settings...)
	}
	return "GODEBUG=" + strings.Join(settings, ",")
}

// goFlagsEnv is the GOFLAGS binding every go command of a run carries:
// gobuild.NoDWARF, the caller's own flags, then the pins the package comment
// promises, building packages packages at a time. The last -gcflags matching a
// package wins, so the caller's own stand over NoDWARF; -debug-info's, on the
// command line (gobuild.CompileFlags), stand over both.
func goFlagsEnv(packages int) string {
	parts := append([]string{gobuild.NoDWARF}, strings.Fields(os.Getenv("GOFLAGS"))...)
	parts = append(parts, fmt.Sprintf("-p=%d", packages), trimpath)
	return "GOFLAGS=" + strings.Join(parts, " ")
}

// trimpath is the flag that keeps a checkout's own path out of what a build
// compiles (the package comment).
const trimpath = "-trimpath"

// CallersGoFlags is the GOFLAGS value inherited without the flags goFlagsEnv
// gives every go command whatever it inherits: what the caller asks for beyond
// them. A NoDWARF that follows another -gcflags stays, for the last one
// matching a package wins: there it undoes the caller's, and goFlagsEnv's own,
// which stands first, would not.
func CallersGoFlags(inherited string) string {
	var kept []string
	compileFlags := false
	for _, flag := range strings.Fields(inherited) {
		if flag == trimpath || flag == gobuild.NoDWARF && !compileFlags {
			continue
		}
		compileFlags = compileFlags || strings.HasPrefix(strings.TrimLeft(flag, "-"), "gcflags=")
		kept = append(kept, flag)
	}
	return strings.Join(kept, " ")
}

// WidePinnedEnv is PinnedEnv for a go command holding slots slots: it builds
// slots packages at a time, each of its processes held to the GOMAXPROCS
// every unit's are. That is its width on core seats. MEASURED 2026-11-10 on the
// daemon's 166 packages: -p=2 averaged 1.5 cores (74 CPU-seconds in 48s), within
// two slots. On the core budget, which counts the cores a unit is expected to use
// and no seats, a module's build and vet run wider (moduleWidths).
func WidePinnedEnv(slots int) []string {
	return []string{goFlagsEnv(slots), GoDebugEnv(), "GOMAXPROCS=2"}
}

func spec(id, suite, dir string, argv []string, env ...string) run.Spec {
	s := run.Spec{Argv: argv, Dir: dir, Env: append(PinnedEnv(), env...)}
	s.ID, s.Suite = id, suite
	return s
}

// resolve is a roster path: relative to the module, or to the repository when
// it starts with "/".
func (l Layout) resolve(p string) string {
	return roster.Resolve(l.Repo, p)
}

func scriptUnits(l Layout, s roster.Suite) (Units, error) {
	path, err := executableScriptPath(l, s)
	if err != nil {
		return Units{}, err
	}
	if s.Slots < 0 {
		return Units{}, fmt.Errorf("suites: %s has a negative width %d", s.Name, s.Slots)
	}
	if s.NpmDeps != "" {
		if err := ensureNpmDeps(l.Repo, filepath.Join(l.Repo, s.NpmDeps)); err != nil {
			return Units{}, err
		}
	}
	u := spec(s.Name, s.Name, filepath.Dir(path), append([]string{path}, s.Args...))
	u.Slots = s.Slots
	u.Env = append(u.Env, fmt.Sprintf("%s=%d", UnitSlotsEnv, u.Width()))
	if s.Keeps != "" {
		kept, err := homeDir(s.Keeps)
		if err != nil {
			return Units{}, err
		}
		u.Env, u.Keeps = append(u.Env, UnitKeptEnv+"="+kept), true
	}
	scriptTests(&u, s)
	return Units{Atomic: []run.Spec{u}}, nil
}

// scriptTests reads a whole script suite's tests off its output: its XCTest
// cases, or the cases its harness reports (tools/lib/lib-harness-report.sh).
func scriptTests(u *run.Spec, s roster.Suite) {
	parse, stream := unitout.ParseHarnessCases, unitout.NewCasesReader
	if s.XCTest {
		parse, stream = unitout.ParseXCTest, unitout.NewXCTestReader
	}
	u.Tests = func(out []byte, passed bool) ([]unitout.Test, error) { return parse(s.Name, out, passed) }
	u.Stream = func() unitout.Reader { return stream(s.Name) }
}

func executableScriptPath(l Layout, s roster.Suite) (string, error) {
	path := l.resolve(s.Path)
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("suites: %s's runner %s: %w", s.Name, path, err)
	}
	if info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("suites: %s's runner %s is not executable", s.Name, path)
	}
	return path, nil
}

// FlatNames is every name BYITEM holds for ITEMS, in ITEMS' order: the one
// name list of a chunk whose suite runs a single pattern
// (Split.ScopesNamesPerItem false).
func FlatNames(items []string, byItem map[string][]string) []string {
	var out []string
	for _, item := range items {
		out = append(out, byItem[item]...)
	}
	return out
}
