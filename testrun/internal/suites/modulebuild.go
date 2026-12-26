package suites

import (
	"fmt"
	"sort"

	"zettel/testrun/internal/gobuild"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/sched"
)

// BuildSlots is the core seats a module build and a program build hold, the
// widest unit's (cores.FirstUnitSeats), and how many packages at a time their go
// command is pinned to by goToolEnv. A module build works on more on the core
// budget (moduleWidths); a program build, never measured wider, does not.
const BuildSlots = 2

// BudgetPerPackage is the cores of the budget in force for each package a
// module's build or vet works on at a time: it is given half the budget (6, 4 and
// 3 packages of the budgets of 12, 8 and 6 cores), while GOMAXPROCS holds each of
// its processes to 2 as ever.
//
// MEASURED 2026-12-26 on a 16-core host, one run at a time:
//   - linking 93 of the daemon's test binaries, every compile cached: 36 and 28s
//     at 2 packages at a time, 25 at 3, 20 and 15 at 4, 13 and 11 at 6, 15 at 8,
//     for 31 to 36 CPU-seconds at every width, the process tree holding 2.0 GB at
//     2, 3.1 at 4, 3.7 at 6 and 4.6 at 8;
//   - 12 test binaries with every daemon package compiled anew: 45 and 36s at 2,
//     36 at 4, 23 at 6;
//   - vetting 93 of the daemon's packages: 4.9 to 8.1s at 1, 2.5 and 6.3 at 3,
//     3.5 at 4, 2.3 to 3.7 at 6, for 5 to 6 CPU-seconds at every width.
//
// The build decided how long a large merge gate took: 169 of its 190s
// (2026-12-26), with every test of the module waiting on it.
const BudgetPerPackage = 2

// MostAbreast is the most packages a module's build or vet works on at a time,
// whatever the budget: 8 at a time took longer than 6 and held more memory.
const MostAbreast = 6

// moduleWidths are the ways a module's build or vet runs on the core budget
// that are wider than BuildSlots, each from the budget that has BudgetPerPackage
// cores for every package it works on. On core seats, and on a smaller budget, it
// runs as its own environment pins it.
//
// THE WIDTH IS SETTLED AS THE UNIT GETS ITS CORES (sched.Unit.On), by the
// reading of what is in force that gives them, so a build never runs wide on
// core seats, whatever changed since the plan. IT IS NO PART OF ANY REUSE KEY
// (invocationOf reads none of it): the same build makes the same binaries at any
// width, so opening the lid reruns nothing.
func moduleWidths() []run.Width {
	var ws []run.Width
	for n := BuildSlots + 1; n <= MostAbreast; n++ {
		ws = append(ws, run.Width{
			Wider: sched.Wider{Budget: float64(n * BudgetPerPackage), Abreast: n},
			Env:   []string{goFlagsEnv(n)},
		})
	}
	return ws
}

// GoBuild is one Go module pass's build unit (internal/gobuild): every
// unit-test binary of the pass, built by one `go test` command. Its packages
// are those whose units remain in the suite's Units (Finish), so a narrowed
// or partly reused suite builds only what it runs.
type GoBuild struct {
	// ID is the build unit's ID: "<suite>:build", or "<suite>:build[<tags>]"
	// for a tagged pass.
	ID    string
	Suite string
	// Options is the build without its packages.
	Options gobuild.Options
	// Needs maps every atomic unit that runs a package's binary, by its ID,
	// to that package. A split names its own (Builds): a selection renames a
	// split's group (one subtest path's own group), so a group is never what
	// ties a split to its binary.
	Needs map[string]string
}

// Builds answers the package of sp whose binary b builds: sp's own Package
// when sp is one of b's pass (its suite and tags), and false for any other
// split (another pass's, or one that runs no Go binary).
func (b GoBuild) Builds(sp Split) (string, bool) {
	if sp.Package == "" || sp.Suite != b.Suite || sp.Tags != b.Options.Tags {
		return "", false
	}
	return sp.Package, true
}

// ModuleBuildID is a module pass's build unit ID.
func ModuleBuildID(suite, tags string) string {
	if tags != "" {
		return suite + ":build[" + tags + "]"
	}
	return suite + ":build"
}

// Spec is the build unit over the packages rels, held to its width: BuildSlots
// on core seats, and moduleWidths on the core budget.
func (b GoBuild) Spec(rels []string) run.Spec {
	o := b.Options
	o.Packages = rels
	sp := pinnedBuild(spec(b.ID, b.Suite, o.Module, append([]string{o.Self, "build-tests"}, o.Args()...)))
	sp.Packages, sp.Widths = len(rels), moduleWidths()
	return sp
}

// pinnedBuild holds a unit whose go command builds and links (a module's
// test binaries, a roster program) to BuildSlots, pinned there by
// goToolEnv: the whole width of a program build, and a module build's on core
// seats (GoBuild.Spec). MEASURED (merge gates of 2026-11-20): a program build held
// to one slot used 1.17-1.45 cores, the go command compiling one package at
// a time while its compiler and linker ran on both of their GOMAXPROCS.
func pinnedBuild(sp run.Spec) run.Spec {
	sp.Env = goToolEnv(BuildSlots)
	sp.Slots = BuildSlots
	return sp
}

// goToolGC lets a unit's compiles, links and vets, each a Go program of its
// own, grow their heap fivefold between collections, where Go's default is
// twofold. No build cache key holds it, so its builds and every other's share
// one compiled copy of a package. MEASURED 2026-12-24, compiling and linking
// the test binaries of five of the heaviest daemon packages under these pins,
// means of three alternating runs on a loaded host: 59.6 CPU-seconds without
// it and 51.8 with it, the largest compile holding 1.9 GB instead of 1.3.
// GOGC=800 saved 2 points more and held more still.
const goToolGC = "GOGC=400"

// goToolEnv is WidePinnedEnv for a unit that only builds or vets. A unit that
// runs tests keeps Go's default, which production has.
func goToolEnv(slots int) []string { return append(WidePinnedEnv(slots), goToolGC) }

// Finish places each of u's module builds and vets over exactly the packages
// whose units u still holds, replacing any build or vet unit placed before;
// one none of whose packages remain is dropped. Every step that drops units
// from a suite (a selection's narrowing, per-package reuse) ends with Finish.
func (u Units) Finish() Units {
	ids := map[string]bool{}
	for _, b := range u.GoBuilds {
		ids[b.ID] = true
	}
	for _, v := range u.GoVets {
		ids[v.ID] = true
	}
	present := map[string]bool{}
	var atomic []run.Spec
	for _, a := range u.Atomic {
		if ids[a.ID] {
			continue
		}
		atomic = append(atomic, a)
		present[a.ID] = true
	}
	var placed []run.Spec
	for _, b := range u.GoBuilds {
		var built []string
		for _, sp := range u.Splits {
			if rel, ok := b.Builds(sp); ok {
				built = append(built, rel)
			}
		}
		if rels := packagesOf(b.Needs, present, built...); len(rels) > 0 {
			placed = append(placed, b.Spec(rels))
		}
	}
	for _, v := range u.GoVets {
		if rels := packagesOf(v.Needs, present); len(rels) > 0 {
			placed = append(placed, v.Spec(rels))
		}
	}
	u.Atomic = append(atomic, placed...)
	return u
}

// packagesOf is the packages a module build or vet serves: those of needs
// (an atomic unit's ID to its package) whose unit is present, and more,
// each once and sorted.
func packagesOf(needs map[string]string, present map[string]bool, more ...string) []string {
	seen := map[string]bool{}
	var rels []string
	add := func(rel string) {
		if !seen[rel] {
			seen[rel] = true
			rels = append(rels, rel)
		}
	}
	for unit, rel := range needs {
		if present[unit] {
			add(rel)
		}
	}
	for _, rel := range more {
		add(rel)
	}
	sort.Strings(rels)
	return rels
}

// need records that the atomic unit runs package rel's binary.
func (b *GoBuild) need(unit, rel string) {
	if b.Needs == nil {
		b.Needs = map[string]string{}
	}
	if old, ok := b.Needs[unit]; ok && old != rel {
		panic(fmt.Sprintf("suites: unit %s runs both %s's and %s's binary", unit, old, rel))
	}
	b.Needs[unit] = rel
}
