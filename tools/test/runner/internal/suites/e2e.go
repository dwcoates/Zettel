package suites

import (
	"fmt"
	"path/filepath"
	"strings"

	"zettel/testrun/internal/run"
	"zettel/testrun/roster"
)

// e2eUnits is the root package split the one Go way (goPkg), with a prebuild
// that fills the shared prebuilt directory every chunk reads; every other
// package of the e2e module is an ordinary Go package.
//
// THE NPM DEPS ARE MADE READY HERE, NEVER BY A UNIT: a unit is confined to
// its own inputs and may not write node_modules into the checkout, so in a
// fresh worktree whose run selects no suite of the shim, a prebuild that
// linked them was refused (2026-12-26).
//
// The module is vetted like every Go module (goVet). Under coverage the e2e module's own code is not measured (it is the harness, not
// a system), but the systems its tests spawn are (SpawnedCovDir).
func e2eUnits(l Layout, s roster.Suite) (Units, error) {
	for _, pkg := range e2eNpmPackages(s) {
		if err := ensureNpmDeps(l.Repo, filepath.Join(l.Repo, pkg)); err != nil {
			return Units{}, err
		}
	}
	dir := l.resolve(s.Path)
	pkgs, err := goTestedPackages(dir)
	if err != nil {
		return Units{}, err
	}
	return e2eUnitsForPackages(l, s, dir, pkgs)
}

// e2eNpmPackages is the npm packages S's worlds run, relative to the
// repository: those whose node_modules it declares as generated.
func e2eNpmPackages(s roster.Suite) []string {
	if s.Reuse == nil {
		return nil
	}
	var pkgs []string
	for _, dir := range s.Reuse.Generated {
		if pkg, ok := strings.CutSuffix(dir, "/node_modules/"); ok {
			pkgs = append(pkgs, pkg)
		}
	}
	return pkgs
}

// e2eUnitsForPackages is e2eUnits for the packages PKGS of the module in DIR.
func e2eUnitsForPackages(l Layout, s roster.Suite, dir string, pkgs []string) (Units, error) {
	work := filepath.Join(l.Work, "e2e")
	u := Units{Atomic: goVets(s, dir)}
	b := moduleBuild(l, s.Name, dir, "", false)
	for i, rel := range pkgs {
		p := b.pkgOf(l, s, rel)
		if l.Coverage {
			p.SpawnedCovDir = SpawnedCovDir(l, s.Name, i)
		}
		var extra []run.Spec
		if rel == "." {
			pre := p.prebuild(filepath.Join(work, "prebuilt"))
			extra = append(extra, pre)
			p.Timeout = "45m"
		}
		if err := u.addPackage(&b, p, extra...); err != nil {
			return Units{}, err
		}
	}
	if len(u.Splits) == 0 {
		return Units{}, fmt.Errorf("suites: %s has no tests under %s", s.Name, dir)
	}
	u.GoBuilds = append(u.GoBuilds, b)
	return u.Finish(), nil
}
