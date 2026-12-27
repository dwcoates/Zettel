package reuse

import (
	"fmt"
	"slices"
	"sort"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/unitcmd"
	"zettel/testrun/roster"
)

// THE RUNNER KEYS A UNIT ONLY THROUGH WHAT IT DOES TO THE UNIT: the code of
// the testrun subcommands the unit's processes run (the confinement every
// keyed unit starts through, the build, stash and check wrappers), the table
// that names them, what makes the unit's process, reads its report and judges
// it (inEveryUnit), and the command lines it is started with, with the tests
// they name (suites.Invocation, in the unit's description). What plans,
// orders, reports or times a run reruns nothing.
//
// Until 2026-12-23 every unit's key held the runner's whole build, so any
// change to the runner reran the whole roster: 99 of the 883 CPU seconds a
// landing's gate spent on units, over the 286 landings before.

// unitcmdPackage declares the table of the subcommands that run in units.
const unitcmdPackage = "zettel/testrun/internal/unitcmd"

// inEveryUnit are the packages every unit's key holds, with all they import,
// beside its commands': what makes its process, what reads its report, and
// what judges it.
var inEveryUnit = []string{
	"zettel/testrun/internal/unitproc",
	"zettel/testrun/internal/unitout",
	"zettel/testrun/internal/verdict",
}

// runnerCode is the runner's build, by import path.
type runnerCode map[string]GoPackage

// listRunner lists the runner's build.
func listRunner(d Deps) (runnerCode, error) {
	pkgs, err := d.GoList(roster.Resolve(d.Repo, "tools/test/runner"), "", false, ".")
	if err != nil {
		return nil, fmt.Errorf("reuse: list the runner's packages: %w", err)
	}
	r := runnerCode{}
	for _, p := range pkgs {
		r[p.ImportPath] = p
	}
	return r, nil
}

// inUnit is the packages whose code runs in, or judges, a unit that runs the
// testrun subcommands COMMANDS.
func (r runnerCode) inUnit(commands []string) ([]GoPackage, error) {
	// The table is held for which function each name runs: the commands it
	// names beside this unit's are no code of the unit's.
	names := map[string]bool{unitcmdPackage: true}
	whole := slices.Clone(inEveryUnit)
	for _, c := range append([]string{unitcmd.Confine}, commands...) {
		pkg, err := unitcmd.Package(c)
		if err != nil {
			return nil, err
		}
		whole = append(whole, pkg)
	}
	for _, pkg := range whole {
		names[pkg] = true
		for _, dep := range r[pkg].Deps {
			names[dep] = true
		}
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	out := make([]GoPackage, 0, len(sorted))
	for _, n := range sorted {
		p, ok := r[n]
		if !ok {
			return nil, fmt.Errorf("reuse: the runner's build does not list %s, whose code runs in its units", n)
		}
		out = append(out, p)
	}
	return out, nil
}

// add places in set the source of the packages inUnit names.
func (r runnerCode) add(set *confine.InputSet, repo string, commands []string) error {
	pkgs, err := r.inUnit(commands)
	if err != nil {
		return err
	}
	return AddGoCompiled(set, repo, pkgs)
}
