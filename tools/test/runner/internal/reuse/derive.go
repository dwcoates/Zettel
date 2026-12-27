package reuse

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/gobuild"
	"zettel/testrun/internal/rootmarker"
	"zettel/testrun/internal/suites"
	"zettel/testrun/roster"
)

// Derive cuts suite s, whose units the run built as u, into its reuse units,
// each with its input set. In a WHOLE run every unit the roster names (Reuse's
// Units and Never) must be one of them: a roster naming a unit the suite does
// not have has drifted from the tree. A narrowed run (Targeted) is not whole,
// and holds only some of the suite's units.
//
// A suite that is never reused is one unit, owning every spec, keyed on
// nothing.
//
// A NARROWED RUN LISTS ONLY ITS OWN UNITS' PACKAGES. It confines
// each test to its own unit's inputs and places nothing, so a Go module's or the Emacs suite's envelope, each a
// listing of every package and program the suite has, would be thrown away:
// on 2026-12-24 a run of one daemon package waited ten minutes for the core
// seats of its listings. Those units have no envelope. A script or e2e suite is
// keyed on its envelope, and a TypeScript package's costs no listing.
func Derive(d Deps, s roster.Suite, u suites.Units, whole bool) (SuiteUnits, error) {
	if s.Reuse == nil {
		return SuiteUnits{Suite: s, Units: []Unit{wholeSuite(s, u, nil, "", s.NeverReused)}}, nil
	}
	var env *confine.InputSet
	if whole || (s.Kind != roster.GoModule && s.Kind != roster.ERT) {
		var err error
		if env, err = SuiteInputs(d, s); err != nil {
			return SuiteUnits{}, fmt.Errorf("reuse: derive %s's inputs: %w", s.Name, err)
		}
	}
	runner, err := listRunner(d)
	if err != nil {
		return SuiteUnits{}, err
	}
	k := unitKeyer{d: d, s: s, runner: runner, runs: u.Invocations, whole: whole}
	su := SuiteUnits{Suite: s}
	switch s.Kind {
	case roster.Script, roster.SplitScript, roster.E2E:
		desc, err := k.unit(env, "", u.Invocations.All())
		if err != nil {
			return SuiteUnits{}, err
		}
		su.Units = []Unit{wholeSuite(s, u, env, desc, "")}
	case roster.GoModule:
		su.Units, su.Infra, err = deriveGo(k, u)
	case roster.Vitest:
		su.Units, su.Infra, err = deriveVitest(k, u, env)
	case roster.ERT:
		su.Units, su.Infra, su.Start, err = deriveERT(k, u)
	case roster.SourceCheck:
		su.Units, err = deriveSourceCheck(k, u)
	default:
		return SuiteUnits{}, fmt.Errorf("reuse: %s is a kind of suite this runner cannot cut into units", s.Name)
	}
	if err != nil {
		return SuiteUnits{}, err
	}
	if whole {
		if err := checkDeclaredUnits(s, su.Units); err != nil {
			return SuiteUnits{}, err
		}
		if err := checkMarkdownRead(d, s, su.Units); err != nil {
			return SuiteUnits{}, err
		}
	}
	if s.Reuse.SourcesOnly {
		for _, unit := range su.Units {
			if unit.Set == nil {
				continue
			}
			if err := unit.Set.Refuse(d.Ignored); err != nil {
				return SuiteUnits{}, fmt.Errorf("reuse: %s's unit %s: %w", s.Name, unit.Name, err)
			}
		}
		if su.Start != nil {
			if err := su.Start.Refuse(d.Ignored); err != nil {
				return SuiteUnits{}, fmt.Errorf("reuse: %s's shared start: %w", s.Name, err)
			}
		}
	}
	// The envelope holds every unit's inputs too, so an infra unit (a build
	// that bundles what the units import) reads whatever they do.
	if env != nil {
		for _, unit := range su.Units {
			if unit.Set != nil {
				env.AddAll(unit.Set)
			}
		}
	}
	su.Envelope = env
	return su, nil
}

// wholeSuite is the one unit of a suite reused whole: every spec of u, keyed
// on set and desc (nil and "" for a never-reused suite).
func wholeSuite(s roster.Suite, u suites.Units, set *confine.InputSet, desc, never string) Unit {
	unit := Unit{Suite: s.Name, Set: set, Desc: desc, Never: never}
	for _, a := range u.Atomic {
		unit.Specs = append(unit.Specs, a.ID)
	}
	for _, sp := range u.Splits {
		unit.Specs = append(unit.Specs, sp.Group)
	}
	return unit
}

// checkDeclaredUnits refuses a Reuse naming a unit the suite does not have.
func checkDeclaredUnits(s roster.Suite, units []Unit) error {
	have := map[string]bool{}
	for _, u := range units {
		have[u.Name] = true
		for _, m := range u.Members {
			have[m] = true
		}
	}
	var stale []string
	markdown := keysOf(s.Reuse.Markdown)
	delete(markdown, "") // every unit
	for _, m := range []map[string]bool{keysOf(s.Reuse.Units), keysOf(s.Reuse.Never), markdown} {
		for name := range m {
			if !have[name] {
				stale = append(stale, name)
			}
		}
	}
	if len(stale) > 0 {
		sort.Strings(stale)
		return fmt.Errorf("reuse: %s's Reuse names %s, which is no unit of the suite (tools/test/runner/roster)", s.Name, strings.Join(stale, ", "))
	}
	return nil
}

// checkMarkdownRead refuses a directory of Reuse.Markdown that no directory of
// the units it is declared for holds: it lets nothing be read.
func checkMarkdownRead(d Deps, s roster.Suite, units []Unit) error {
	for _, name := range sortedKeys(s.Reuse.Markdown) {
		var sets []*confine.InputSet
		for _, u := range units {
			if u.Set != nil && (name == "" || name == u.Name) {
				sets = append(sets, u.Set)
			}
			if own := u.MemberSets[name]; own != nil {
				sets = append(sets, own)
			}
		}
		for _, p := range s.Reuse.Markdown[name] {
			rel, _, err := RepoPath(d, p)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(sets, func(set *confine.InputSet) bool { return set.ReadsMarkdownOf(rel) }) {
				return fmt.Errorf("reuse: %s declares that %s reads the Markdown of %s, which none of its directories holds (tools/test/runner/roster)", s.Name, unitsNamed(name), p)
			}
		}
	}
	return nil
}

// unitsNamed says which units a declaration under name is for.
func unitsNamed(name string) string {
	if name == "" {
		return "every unit of it"
	}
	return "its unit " + name
}

func keysOf[V any](m map[string]V) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}

// unitBuilder gathers a suite's units by name, in first-seen order.
type unitBuilder struct {
	suite roster.Suite
	order []string
	units map[string]*Unit
	infra []string
	// batchOf is the batch that runs each file.
	batchOf map[string]string
}

func newUnitBuilder(s roster.Suite) *unitBuilder {
	return &unitBuilder{suite: s, units: map[string]*Unit{}, batchOf: map[string]string{}}
}

// own gives spec id to the unit named name.
func (b *unitBuilder) own(name, id string) *Unit {
	u, ok := b.units[name]
	if !ok {
		u = &Unit{Suite: b.suite.Name, Name: name, Never: b.suite.Reuse.Never[name]}
		b.units[name] = u
		b.order = append(b.order, name)
	}
	u.Specs = append(u.Specs, id)
	return u
}

// batch gives split sp to the batch named name, whose members are its files. A
// file has one key and one record whichever batch runs it, so one that two
// batches run is refused.
func (b *unitBuilder) batch(name string, sp suites.Split) error {
	if _, dup := b.units[name]; dup {
		return fmt.Errorf("reuse: %s cuts two splits into the batch %s", b.suite.Name, name)
	}
	for _, f := range sp.Items {
		if other, dup := b.batchOf[f]; dup {
			return fmt.Errorf("reuse: %s runs %s in two batches, %s and %s", b.suite.Name, f, other, name)
		}
		b.batchOf[f] = name
	}
	b.own(name, sp.Group).Members = append([]string(nil), sp.Items...)
	return nil
}

// keyMembers keys each member of a batch on its own: what every member reads
// (common), what the roster declares it reads, what reads adds, and how it
// runs. The batch's set is them all.
func (b *unitBuilder) keyMembers(k unitKeyer, unit *Unit, common *confine.InputSet, reads func(own *confine.InputSet, member string) error) error {
	set := confine.NewInputSet()
	set.AddAll(common)
	unit.MemberSets, unit.MemberDescs = map[string]*confine.InputSet{}, map[string]string{}
	for _, m := range unit.Members {
		own, err := memberBase(k.d, k.s, m, common)
		if err != nil {
			return err
		}
		if err := reads(own, m); err != nil {
			return err
		}
		unit.MemberSets[m] = own
		if unit.MemberDescs[m], err = k.member(own, m); err != nil {
			return err
		}
		set.AddAll(own)
	}
	unit.Set = set
	return nil
}

// list is the units, in first-seen order.
func (b *unitBuilder) list() []Unit {
	out := make([]Unit, 0, len(b.order))
	for _, n := range b.order {
		out = append(out, *b.units[n])
	}
	return out
}

// unitKeyer keys the units of one suite on how each runs.
type unitKeyer struct {
	d      Deps
	s      roster.Suite
	runner runnerCode
	runs   suites.Invocations
	// whole is a run of whole suites, false for a narrowed one (Derive).
	whole bool
}

// unit keys the unit named name, which is the plan's units IDS (split groups
// as planned, atomic unit IDs), on how they run: it places in set the runner
// code they run and answers the unit's description.
func (k unitKeyer) unit(set *confine.InputSet, name string, ids []string) (string, error) {
	inv, err := k.runs.Merge(ids)
	if err != nil {
		return "", fmt.Errorf("reuse: %s's unit %q: %w", k.s.Name, name, err)
	}
	if err := k.runner.add(set, k.d.Repo, inv.Commands); err != nil {
		return "", fmt.Errorf("reuse: %s's unit %q: %w", k.s.Name, name, err)
	}
	return unitDesc(k.s, name, inv), nil
}

// unitDesc is a unit's key beside its files: its own name, how it runs, and
// what of its suite's roster entry the runner acts on without it showing in
// either: the subtrees the unit may read unhashed (Generated), whether it is
// refused what git ignores (SourcesOnly), and what its host facts ask
// (hostFactsDesc).
//
// THE REST OF THE ENTRY IS LEFT OUT, since each field shows in the unit's
// files (what it declares) or in its command lines (its widths, its build
// tags, its programs), or decides only how a run plans it. An entry held
// whole reran every unit of the suite for one unit's declaration.
func unitDesc(s roster.Suite, name string, inv suites.Invocation) string {
	return fmt.Sprintf("suite=%q unit=%q generated=%q sources_only=%t runs=%q",
		s.Name, name, s.Reuse.Generated, s.Reuse.SourcesOnly, inv.Specs) + hostFactsDesc(s, name)
}

// placeGo places a Go listing in a set: AddGoPackages, or AddGoCompiled for a
// unit that only links or starts what the listing builds.
type placeGo func(set *confine.InputSet, repo string, pkgs []GoPackage) error

// declaredSet is what the roster declares every unit of the suite reads, and
// what it declares the unit named name does.
func declaredSet(d Deps, s roster.Suite, name string) (*confine.InputSet, error) {
	set := confine.NewInputSet()
	if err := addDeclared(d, set, s.Kind, s.Reuse); err != nil {
		return nil, fmt.Errorf("reuse: %s: %w", s.Name, err)
	}
	if err := addUnitDeclared(d, set, s, name); err != nil {
		return nil, fmt.Errorf("reuse: %s's unit %s: %w", s.Name, name, err)
	}
	return set, nil
}

// GO MODULES. A package's unit is its split and its checks (the compiled
// check of a package whose test files hold no test, its prebuild), named by
// its path and, under a tagged pass, its tags: "internal/foo",
// "integration[integration]". Its inputs are every package its test binary
// links, by the Go tool's own listing (`go list -deps -test`), and the
// programs its tests start, and its vet check reads its verdict from the
// pass's vet; the integration pass (Suite.IntegrationTags) only runs what it
// links and starts, so it takes the files those builds compile rather than
// their package directories (AddGoCompiled); a package without test files is a unit of its vet check alone,
// over the package's own graph. The module builds and vets are infra; a
// VetTags vet is a unit over the whole module's listing.

// goGroupUnit is the unit name of a Go package's chunk group
// ("<suite>:<rel>[<tags>]"), its package and its tags.
func goGroupUnit(suite, group string) (name, rel, tags string, err error) {
	name, ok := strings.CutPrefix(group, suite+":")
	if !ok || name == "" {
		return "", "", "", fmt.Errorf("reuse: %q is no package group of %s", group, suite)
	}
	rel = name
	if i := strings.LastIndex(name, "["); i >= 0 && strings.HasSuffix(name, "]") {
		rel, tags = name[:i], name[i+1:len(name)-1]
	}
	return name, rel, tags, nil
}

// goPackageUnit is the unit name of the package rel under a pass (tags).
func goPackageUnit(rel, tags string) string {
	if tags != "" {
		return rel + "[" + tags + "]"
	}
	return rel
}

func deriveGo(k unitKeyer, u suites.Units) ([]Unit, []string, error) {
	d, s := k.d, k.s
	dir := roster.Resolve(d.Repo, s.Path)
	modulePath, err := gobuild.ModulePath(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("reuse: %s: %w", s.Name, err)
	}
	b := newUnitBuilder(s)
	// tested is whether the package has test files: its split or its
	// compiled check says so. A package only its vet check names has none.
	type pkg struct {
		rel, tags string
		tested    bool
	}
	pkgs := map[string]pkg{}
	vets := map[string]string{}
	for _, sp := range u.Splits {
		name, _, _, err := goGroupUnit(s.Name, sp.Group)
		if err != nil {
			return nil, nil, err
		}
		if sp.Package == "" {
			panic(fmt.Sprintf("reuse: %s's Go split %s names no package", s.Name, sp.Group))
		}
		// THE SPLIT NAMES ITS OWN PACKAGE: a selection narrowed to a subtest
		// path groups it as "<package group>/<test path>", which no parse of
		// the group can tell from a package path.
		b.own(name, sp.Group)
		pkgs[name] = pkg{sp.Package, sp.Tags, true}
	}
	moduleVets := map[string]bool{}
	for _, v := range u.GoVets {
		moduleVets[v.ID] = true
	}
	for _, a := range u.Atomic {
		id := a.ID
		switch {
		case id == suites.ModuleBuildID(s.Name, "") || strings.HasPrefix(id, s.Name+":build["):
			b.infra = append(b.infra, id)
		case moduleVets[id]:
			// A module pass's vet serves its packages' check units, as its
			// build serves their test units.
			b.infra = append(b.infra, id)
		case strings.HasSuffix(id, ":vet") && id != s.Name+":vet":
			// A package's vet check is its own unit's: the package's test
			// binary graph is everything vet reads to analyze it.
			name, rel, tags, err := goGroupUnit(s.Name, strings.TrimSuffix(id, ":vet"))
			if err != nil {
				return nil, nil, err
			}
			b.own(name, id)
			if _, named := pkgs[name]; !named {
				pkgs[name] = pkg{rel, tags, false}
			}
		case id == s.Name+":vet":
			b.own("vet", id)
			vets["vet"] = ""
		case strings.HasPrefix(id, s.Name+":vet["):
			tag := strings.TrimSuffix(strings.TrimPrefix(id, s.Name+":vet["), "]")
			b.own("vet["+tag+"]", id)
			vets["vet["+tag+"]"] = tag
		case id == s.Name+":coverage":
			b.own("coverage", id).Never = "a coverage report is rebuilt by every coverage run, which reuses nothing"
		case strings.HasSuffix(id, ":compiled") || strings.HasSuffix(id, ":prebuild"):
			group := id[:strings.LastIndex(id, ":")]
			name, rel, tags, err := goGroupUnit(s.Name, group)
			if err != nil {
				return nil, nil, err
			}
			b.own(name, id)
			pkgs[name] = pkg{rel, tags, true}
		default:
			return nil, nil, fmt.Errorf("reuse: %s's unit %s is no package's, vet's or build's", s.Name, id)
		}
	}
	// A package's own part of a listing is the same whatever else is listed, so
	// a narrowed run lists the packages it names. A module's vet reads them all.
	patterns := func(tags string) []string {
		if k.whole || slices.Contains(slices.Collect(maps.Values(vets)), tags) {
			return []string{everyPackage}
		}
		named := map[string]bool{}
		for _, p := range pkgs {
			if p.tags == tags {
				named["./"+p.rel] = true
			}
		}
		return sortedKeys(named)
	}
	listings := map[string]map[string]GoPackage{}
	listed := map[string][]GoPackage{}
	listing := func(tags string) (map[string]GoPackage, error) {
		if m, ok := listings[tags]; ok {
			return m, nil
		}
		pkgs, err := d.GoList(dir, tags, true, patterns(tags)...)
		if err != nil {
			return nil, fmt.Errorf("reuse: list %s's packages: %w", s.Name, err)
		}
		m := map[string]GoPackage{}
		for _, p := range pkgs {
			m[p.ImportPath] = p
		}
		listings[tags], listed[tags] = m, pkgs
		return m, nil
	}
	modRel, inside, err := relInside(d.Repo, dir)
	if err != nil {
		return nil, nil, err
	}
	if !inside {
		return nil, nil, fmt.Errorf("reuse: %s's module %s is outside the checkout", s.Name, dir)
	}
	for _, name := range b.order {
		unit := b.units[name]
		if unit.Never != "" {
			continue
		}
		// THE INTEGRATION PASS only links its test binary and starts its
		// programs, so it takes what those builds compile: a test file or a
		// page of prose beside a dependency changes neither.
		tag, isVet := vets[name]
		p := pkgs[name]
		place := placeGo(AddGoPackages)
		if !isVet && s.IntegrationTags != "" && p.tags == s.IntegrationTags {
			place = AddGoCompiled
		}
		if !isVet {
			// A SELECTION NARROWED TO A TEST PATH NAMES ITS UNIT BY THE PATH
			// ("<package>/<test path>"): it is keyed as the package it runs,
			// which is how the merge gate runs it.
			name = goPackageUnit(p.rel, p.tags)
		}
		set, err := declaredSet(d, s, name)
		if err != nil {
			return nil, nil, err
		}
		if isVet {
			if _, err := listing(tag); err != nil {
				return nil, nil, err
			}
			if err := AddPatternWalk(set, d.Repo, modRel); err != nil {
				return nil, nil, err
			}
			if err := AddWorkspace(set, d.Repo); err != nil {
				return nil, nil, err
			}
			if err := AddGoPackages(set, d.Repo, listed[tag]); err != nil {
				return nil, nil, err
			}
			unit.Set = set
			if unit.Desc, err = k.unit(set, name, unit.Specs); err != nil {
				return nil, nil, err
			}
			continue
		}
		byPath, err := listing(p.tags)
		if err != nil {
			return nil, nil, err
		}
		// A package without test files is only vetted: vet reads the package
		// and what it imports. A tested one's listing must hold its binary.
		main := gobuild.ImportPath(modulePath, p.rel)
		if p.tested {
			main += ".test"
		}
		if err := addTestBinary(d, set, byPath, main, place); err != nil {
			return nil, nil, fmt.Errorf("reuse: %s tests %s: %w", s.Name, name, err)
		}
		if err := addProgramGraphs(d, set, s, s.Programs[p.rel], place); err != nil {
			return nil, nil, err
		}
		if p.tested {
			if err := addTestedDir(d, set, byPath, main); err != nil {
				return nil, nil, fmt.Errorf("reuse: %s tests %s: %w", s.Name, name, err)
			}
		}
		unit.Set = set
		// THE PACKAGE'S UNITS AS THE WHOLE PLAN HOLDS THEM: a run narrowed to
		// its tests alone drops its vet check, and must key it as the merge
		// gate does.
		if unit.Desc, err = k.unit(set, name, k.runs.OfPackage(s.Name, p.rel, p.tags)); err != nil {
			return nil, nil, err
		}
	}
	return b.list(), b.infra, nil
}

// addTestBinary places main, a test binary ("<import path>.test") or an
// untested package ("<import path>"), and every package it depends on, by the
// listing byPath.
func addTestBinary(d Deps, set *confine.InputSet, byPath map[string]GoPackage, main string, place placeGo) error {
	m, ok := byPath[main]
	if !ok {
		return fmt.Errorf("the listing holds no test binary %s", main)
	}
	pkgs := []GoPackage{m}
	for _, dep := range m.Deps {
		p, ok := byPath[dep]
		if !ok {
			return fmt.Errorf("%s links %s, which the listing does not hold", main, dep)
		}
		pkgs = append(pkgs, p)
	}
	return place(set, d.Repo, pkgs)
}

// addTestedDir places what the test binary main reads of its own package's
// directory and no build lists: the listing of the directory, which is the
// binary's working directory (getcwd fails inside a sandbox that refuses it),
// and its testdata tree, which `go test` gives the package by convention. A
// binary that finds the repository's root (rootmarker.FinderPackage) reads
// the file that marks it, and looks for it in every directory on the way up
// from its own (addRootLookups).
func addTestedDir(d Deps, set *confine.InputSet, byPath map[string]GoPackage, main string) error {
	rel, inside, err := relInside(d.Repo, byPath[main].Dir)
	if err != nil {
		return err
	}
	if !inside {
		return fmt.Errorf("the tested package of %s is outside the checkout", main)
	}
	if err := set.AddDir(rel); err != nil {
		return err
	}
	if slices.Contains(byPath[main].Deps, rootmarker.FinderPackage) {
		if err := set.AddFile(rootmarker.File); err != nil {
			return err
		}
		if err := addRootLookups(d, set, rel); err != nil {
			return err
		}
	}
	return addTestdataDir(set, d.Repo, rel)
}

// addRootLookups declares where the root finder looks before it reaches the
// repository's root: the marker's path under rel and under each directory
// above it. A confined unit refused one of them would fail on the refusal
// rather than go on up, however deep its package sits.
func addRootLookups(d Deps, set *confine.InputSet, rel string) error {
	graph := NewImportGraph(d.Repo)
	for dir := rel; dir != "." && dir != ""; dir = path.Dir(dir) {
		if err := graph.addLookup(set, path.Join(dir, rootmarker.File)); err != nil {
			return err
		}
	}
	return nil
}

// addProgramGraphs places the build graph of each shared program names: a
// unit that starts a program reads what the program is built from.
func addProgramGraphs(d Deps, set *confine.InputSet, s roster.Suite, names []string, place placeGo) error {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	for _, n := range sorted {
		p, ok := roster.LookupProgram(n)
		if !ok {
			return fmt.Errorf("reuse: %s runs the program %q, which the roster does not declare", s.Name, n)
		}
		pkgs, err := d.GoList(roster.Resolve(d.Repo, p.Module), "", false, p.Package)
		if err != nil {
			return err
		}
		if err := place(set, d.Repo, pkgs); err != nil {
			return err
		}
	}
	return nil
}

// memberBase is a batch member's input set before its own graph: what every
// member of its batch reads (common) and what the roster declares the member
// reads.
func memberBase(d Deps, s roster.Suite, member string, common *confine.InputSet) (*confine.InputSet, error) {
	own := confine.NewInputSet()
	own.AddAll(common)
	if err := addUnitDeclared(d, own, s, member); err != nil {
		return nil, fmt.Errorf("reuse: %s's file %s: %w", s.Name, member, err)
	}
	return own, nil
}

// member keys one member of a batch (unit), by its file: never by its batch's
// name or its batch-mates, so moving a file between batches, or resizing the
// suite's batches, leaves its key as it was. The file's invocation is its own
// (suites.FileInvocation).
func (k unitKeyer) member(set *confine.InputSet, file string) (string, error) {
	return k.unit(set, "file:"+file, []string{suites.FileInvocation(file)})
}

// addVitestGraph adds to set the import closure of roots and every tree a file
// of it walks (addImportGraph), answering set. suite, batch and members name
// the failure.
func addVitestGraph(graph *ImportGraph, set *confine.InputSet, roots []string, suite, batch string, members []string) (*confine.InputSet, error) {
	files, err := addImportGraph(graph, set, roots)
	if err == nil {
		err = graph.refuseComputedImports(files, roster.ComputedImports)
	}
	if err != nil {
		return nil, fmt.Errorf("reuse: %s's batch %s (%s): %w", suite, batch, strings.Join(members, ", "), err)
	}
	return set, nil
}

// addSharedVitestGraph is addVitestGraph for roots every file of the suite reads:
// its vitest config, the config's setup files, and what its integration build
// compiles. None of their graph may walk a directory (ImportGraph.refuseTrees).
func addSharedVitestGraph(graph *ImportGraph, set *confine.InputSet, roots []string, suite, batch string, members []string) error {
	files, err := graph.Closure(roots)
	if err == nil {
		err = graph.refuseTrees(files)
	}
	if err != nil {
		return fmt.Errorf("reuse: %s: %w", suite, err)
	}
	_, err = addVitestGraph(graph, set, roots, suite, batch, members)
	return err
}

// addImportGraph adds to set the import closure of roots, and every tree a file
// of the closure walks (ImportGraph.ReadTrees). It answers the closure.
//
// IT PLACES NO DIRECTORY'S LISTING. Vite and node find a module by asking for
// each path it may be at, and every file at one is in the closure
// (ImportGraph.resolve). A tool that finds modules by listing their
// directories, as esbuild and the compiler do, needs addListings too.
func addImportGraph(graph *ImportGraph, set *confine.InputSet, roots []string) ([]string, error) {
	files, err := graph.Closure(roots)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if err := set.AddFile(f); err != nil {
			return nil, err
		}
	}
	trees, err := graph.ReadTrees(files)
	if err != nil {
		return nil, err
	}
	for _, t := range trees {
		if err := set.AddTree(t); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// addListings adds to set the listing of the directory of every file of from.
func addListings(set, from *confine.InputSet) error {
	for _, f := range from.Files() {
		if err := set.AddDir(path.Dir(f)); err != nil {
			return err
		}
	}
	return nil
}

// addDeclaredImports adds to set the import graph of the roster's Imports: a
// file is its own root, and every script file under a "/"-ended directory is
// one, but for what git ignores.
func addDeclaredImports(d Deps, set *confine.InputSet, imports []string) error {
	var roots []string
	for _, p := range imports {
		rel, tree, err := RepoPath(d, p)
		if err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(d.Repo, filepath.FromSlash(rel))); err != nil {
			return placedErr("find the import", rel, err)
		}
		if !tree {
			roots = append(roots, rel)
			continue
		}
		before := len(roots)
		err = filepath.WalkDir(filepath.Join(d.Repo, filepath.FromSlash(rel)), func(abs string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			f, err := filepath.Rel(d.Repo, abs)
			if err != nil {
				return err
			}
			f = filepath.ToSlash(f)
			switch {
			case e.IsDir() && d.Ignored.Has(f+"/"):
				return fs.SkipDir
			case !e.IsDir() && !d.Ignored.Has(f) && scannedExts[path.Ext(f)]:
				roots = append(roots, f)
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("the imports directory %q: %w", p, err)
		}
		if len(roots) == before {
			return fmt.Errorf("the imports directory %q holds no script file: %w", p, &MissingInputError{Path: rel, Err: fs.ErrNotExist})
		}
	}
	// The tool handed them may bundle with esbuild.
	named := confine.NewInputSet()
	if _, err := addImportGraph(NewImportGraph(d.Repo), named, roots); err != nil {
		return err
	}
	set.AddAll(named)
	return addListings(set, named)
}

// VITEST. Each batch of test files (suites.BatchFiles) is one unit, named by
// its batch, confined as a whole: its inputs are every member's import graph,
// with its config's and the config's setup files', the package's manifests,
// and the runner's reporter, so a member reading what no member declares
// fails loudly. The integration batch's members also read what the
// integration build compiles, named by the roster's IntegrationEntries (the
// bundle's entry and the build script, by their graphs): the integration
// files spawn that bundle, and each member's set is its digest, which decides
// its reuse and the merge queue's race findings, so a change to the code
// under test must change it even where the member's own imports never reach.
// NO FILE IS KEYED ON WHAT ELSE THE PACKAGE HOLDS: a batch's vitest is given its
// files and lists nothing to find them (tools/test/runner/vitest/named-files.mjs), so its
// profile refuses the listing of any directory no member declares. While each
// key held them all, a file added or removed anywhere in the package reran
// every test file of it, in 14 of 43 landings on the webapp (2026-12-26). So what
// every file reads may walk no directory either (addSharedVitestGraph).
// The typecheck, knip and lint are each one unit over the package's tree and every
// file's graph; the integration bundle's build is infra.

// vitestManifests are the package files every vitest unit reads when present.
var vitestManifests = []string{"package.json", "package-lock.json", "tsconfig.json", ".npmrc"}

func deriveVitest(k unitKeyer, u suites.Units, env *confine.InputSet) ([]Unit, []string, error) {
	d, s := k.d, k.s
	pkgRel, _, err := RepoPath(d, s.Path)
	if err != nil {
		return nil, nil, err
	}
	reporter, _, err := RepoPath(d, "tools/test/runner/vitest")
	if err != nil {
		return nil, nil, err
	}
	b := newUnitBuilder(s)
	configOf := map[string]string{}
	for _, sp := range u.Splits {
		batch, config, err := suites.VitestBatchOfGroup(s, sp.Group)
		if err != nil {
			return nil, nil, err
		}
		if err := b.batch(batch, sp); err != nil {
			return nil, nil, err
		}
		configOf[batch] = config
	}
	var checks []string
	for _, a := range u.Atomic {
		switch a.ID {
		case s.Name + ":typecheck", s.Name + ":knip", s.Name + ":lint":
			check := strings.TrimPrefix(a.ID, s.Name+":")
			checks = append(checks, check)
			b.own(check, a.ID)
		case s.Name + ":integration-build":
			b.infra = append(b.infra, a.ID)
		case s.Name + ":coverage":
			b.own("coverage", a.ID).Never = "a coverage report is rebuilt by every coverage run, which reuses nothing"
		default:
			return nil, nil, fmt.Errorf("reuse: %s's unit %s is no file's, typecheck's, knip's, lint's or build's", s.Name, a.ID)
		}
	}
	graph := NewImportGraph(d.Repo)
	scopes, err := newScope(d, graph)
	if err != nil {
		return nil, nil, err
	}
	all := confine.NewInputSet()
	for _, name := range b.order {
		unit := b.units[name]
		config, ok := configOf[name]
		if !ok || unit.Never != "" {
			continue
		}
		// The batch's own declarations and the suite's: each member adds its
		// own below.
		set, err := declaredSet(d, s, name)
		if err != nil {
			return nil, nil, err
		}
		if err := set.AddFlatDir(reporter); err != nil {
			return nil, nil, err
		}
		// Node asks for the directory it was started in, which macOS answers by
		// reading that directory: the package's own names, and none below them.
		if err := set.AddDir(pkgRel); err != nil {
			return nil, nil, err
		}
		for _, m := range vitestManifests {
			if err := graph.addLookup(set, path.Join(pkgRel, m)); err != nil {
				return nil, nil, err
			}
		}
		configRel := path.Join(pkgRel, config)
		setup, err := graph.SetupFiles(configRel)
		if err != nil {
			return nil, nil, err
		}
		// What every member reads beside its own graph: the set so far, and
		// the config's and its setup files' graphs.
		if err := addSharedVitestGraph(graph, set, append([]string{configRel}, setup...), s.Name, name, unit.Members); err != nil {
			return nil, nil, err
		}
		// An integration file runs the bundle the integration build compiles,
		// which its own graph never reaches: every member reads the build's
		// entries' graphs.
		if s.IntegrationConfig != "" && config == s.IntegrationConfig {
			for _, e := range s.IntegrationEntries {
				entry := path.Join(pkgRel, e)
				if ok, err := graph.isFile(entry); err != nil {
					return nil, nil, err
				} else if !ok {
					return nil, nil, fmt.Errorf("reuse: %s declares the integration entry %s, which is not a file: %w", s.Name, e, &MissingInputError{Path: entry, Err: fs.ErrNotExist})
				}
				if err := addSharedVitestGraph(graph, set, []string{entry}, s.Name, name, unit.Members); err != nil {
					return nil, nil, err
				}
			}
		}
		if err := b.keyMembers(k, unit, set, func(own *confine.InputSet, m string) error {
			file := path.Join(pkgRel, m)
			if _, err := addVitestGraph(graph, own, []string{file}, s.Name, name, []string{m}); err != nil {
				return err
			}
			snapshot := snapshotOf(file)
			held, err := graph.isFile(snapshot)
			if err != nil {
				return err
			}
			if held {
				if err := own.AddFile(snapshot); err != nil {
					return err
				}
			}
			return scopes.add(own)
		}); err != nil {
			return nil, nil, err
		}
		all.AddAll(unit.Set)
	}
	for _, check := range checks {
		if b.units[check].Never != "" {
			continue
		}
		// tsc, knip and eslint each read the package's whole tree and every file it
		// imports, which they find by listing its directory.
		set, err := declaredSet(d, s, check)
		if err != nil {
			return nil, nil, err
		}
		set.AddAll(env)
		set.AddAll(all)
		if err := addListings(set, all); err != nil {
			return nil, nil, err
		}
		if err := scopes.add(set); err != nil {
			return nil, nil, err
		}
		if check == knipCheck {
			if err := scopes.addKnip(set); err != nil {
				return nil, nil, err
			}
		}
		b.units[check].Set = set
		if b.units[check].Desc, err = k.unit(set, check, b.units[check].Specs); err != nil {
			return nil, nil, err
		}
	}
	return b.list(), b.infra, nil
}

// ERT. Each test file is its own unit, run in its own Emacs, named by its
// file name. Its inputs are the file, the helpers every file loads first, the
// module files the helpers load (loader.el and every lisp module it loads),
// what the file loads beside them, the generated Go files it reads as text,
// and the runner's driver.
//
// THE FAKE DAEMON IS THE INPUT OF THE FILES THAT START IT, by its build graph
// (its build is infra): those that load ertDaemonHelpers, the one file that
// names its path (src/emacs/lisp/test-rules-suites.el holds that). It links the whole
// frontend contract, so while every file was keyed on it any change to a
// message reran them all, and 8 of 115 start a daemon (2026-12-23).

func deriveERT(k unitKeyer, u suites.Units) ([]Unit, []string, *confine.InputSet, error) {
	d, s := k.d, k.s
	lispRel, _, err := RepoPath(d, s.Path)
	if err != nil {
		return nil, nil, nil, err
	}
	driver, _, err := RepoPath(d, "tools/test/runner/ert")
	if err != nil {
		return nil, nil, nil, err
	}
	b := newUnitBuilder(s)
	for _, sp := range u.Splits {
		batch, ok := strings.CutPrefix(sp.Group, s.Name+"/")
		if !ok || batch == "" {
			return nil, nil, nil, fmt.Errorf("reuse: %q is no batch group of %s", sp.Group, s.Name)
		}
		if err := b.batch(batch, sp); err != nil {
			return nil, nil, nil, err
		}
	}
	for _, a := range u.Atomic {
		if a.ID != s.Name+":fakedaemon" {
			return nil, nil, nil, fmt.Errorf("reuse: %s's unit %s is no file's or the fake daemon's build", s.Name, a.ID)
		}
		b.infra = append(b.infra, a.ID)
	}
	loaded, err := ERTModuleSources(d.Repo, lispRel)
	if err != nil {
		return nil, nil, nil, err
	}
	// place adds the files, the generated Go files they read as text, and the
	// fake daemon where they start it.
	place := func(set *confine.InputSet, files []string) error {
		for _, f := range files {
			if err := set.AddFile(f); err != nil {
				return err
			}
		}
		texts, err := ERTGoTexts(d.Repo, files)
		if err != nil {
			return err
		}
		for _, f := range texts {
			if err := set.AddText(f); err != nil {
				return err
			}
		}
		if slices.Contains(files, path.Join(lispRel, ertDaemonHelpers)) {
			fake, err := d.GoList(filepath.Join(roster.Resolve(d.Repo, s.Path), "testsupport", "fakedaemon"), "", false, ".")
			if err != nil {
				return err
			}
			return AddGoPackages(set, d.Repo, fake)
		}
		return nil
	}
	// START IS WHAT EVERY FILE READS: the image a run's batches start from
	// (suites.Prepared) reads nothing else.
	start, err := declaredSet(d, s, "")
	if err != nil {
		return nil, nil, nil, err
	}
	if err := start.AddFlatDir(driver); err != nil {
		return nil, nil, nil, err
	}
	if err := place(start, loaded); err != nil {
		return nil, nil, nil, err
	}
	for _, name := range b.order {
		unit := b.units[name]
		if unit.Never != "" {
			continue
		}
		// What the roster declares the batch itself reads, every member reads.
		common, err := memberBase(d, s, name, start)
		if err != nil {
			return nil, nil, nil, err
		}
		if err := b.keyMembers(k, unit, common, func(own *confine.InputSet, m string) error {
			loads, err := ERTFileLoads(d.Repo, lispRel, m, loaded)
			if err != nil {
				return err
			}
			return place(own, loads)
		}); err != nil {
			return nil, nil, nil, err
		}
	}
	return b.list(), b.infra, start, nil
}
