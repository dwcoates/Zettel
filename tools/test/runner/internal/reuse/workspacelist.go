package reuse

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"zettel/testrun/internal/command"
	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/gobuild"
	"zettel/testrun/internal/gowork"
	"zettel/testrun/internal/suites"
	"zettel/testrun/roster"
)

// ONE LISTING ANSWERS EVERY GO MODULE of a whole run. An optimization: each
// module listed by its own command read again the packages it shares with the
// others, and a shared program's again. Measured 2026-12-24, warm: 2.7
// CPU-seconds for the one listing of the suites' 15 modules, 14.6 for theirs and
// their programs'.
//
// UNDER TAGS ONLY ONE MODULE IS LISTED UNDER, that module is listed alone:
// listing the others beside it under them would answer nothing.
//
// The one listing is made in the workspace, where a module may build from what
// its go.mod and go.sum do not state, which a lone listing refuses. So every
// answer is held to them (gowork.Stated.Check).

// everyPackage is the pattern of a module's every package.
const everyPackage = "./..."

// listingTags are the build tags suite s lists its module's every package
// under, "" first; nil for a suite that lists none.
func listingTags(s roster.Suite) []string {
	if s.Reuse == nil || (s.Kind != roster.GoModule && s.Kind != roster.E2E) {
		return nil
	}
	tags := []string{""}
	if s.IntegrationTags != "" {
		tags = append(tags, s.IntegrationTags)
	}
	return append(tags, s.VetTags...)
}

// listedModules are the module directories the suites list whole, relative to
// the repository, by build tags.
func listedModules(all []roster.Suite) map[string][]string {
	out := map[string][]string{}
	for _, s := range all {
		for _, tags := range listingTags(s) {
			if dir := filepath.Clean(filepath.FromSlash(s.Path)); !slices.Contains(out[tags], dir) {
				out[tags] = append(out[tags], dir)
			}
		}
	}
	return out
}

// workspaceListFields are the fields of one record of the one listing: those
// of a lone one, and what of a package failed to load.
const workspaceListFields = goListFields + ",DepOnly,Incomplete,Error,DepsErrors"

// ExecWorkspaceList is GoLister over the real `go list -e -deps -test -json`
// in the workspace at the repository repo, through a copy of its go.work, since
// the go command adds the checksums it finds missing (gowork.InCopy). A module
// whose own go.sum lacks one is refused by its answer.
//
// PWD IS repo'S OWN SPELLING, which the copy names the modules by: the go
// command trusts an inherited one that reaches repo through a symlink, and then
// finds no module where a pattern points.
//
// A PACKAGE THAT DOES NOT LOAD IS A RECORD THAT SAYS SO (-e), so one module's
// defect leaves the others' answers. What fails the whole command is what no
// module of the workspace builds with: a go.work or go.mod that cannot be read,
// or source that is not what a go.sum says.
func ExecWorkspaceList(repo, tags string, _ bool, patterns ...string) ([]GoPackage, error) {
	args := []string{"list", "-e", "-deps", "-test", "-json=" + workspaceListFields}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	var out []byte
	err := gowork.InCopy(repo, func(file string) (err error) {
		out, err = command.Output(command.Call{
			What: "list the packages of every Go module", Limit: workspaceListLimit,
			Dir: repo, Env: append(confine.CanonicalOver(os.Environ()), suites.GoDebugEnv(), "GOWORK="+file, "PWD="+repo),
			Name: "go", Args: append(args, patterns...),
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("reuse: %w", asTreeFault(err))
	}
	return DecodeGoList(out)
}

// WorkspaceGoList is GoLister over one listing per set of build tags. all
// lists the modules (listedModules) of the workspace at repo, once per set, and
// answers what is asked of any of them: its every package with their tests, or
// one package without. Whatever else is asked goes to lone, as does everything
// under tags that only one module is listed under.
func WorkspaceGoList(repo string, modules map[string][]string, all, lone GoLister) GoLister {
	type listing struct {
		once sync.Once
		w    workspaceListing
		err  error
	}
	listings := map[string]*listing{}
	for tags, dirs := range modules {
		if len(dirs) > 1 {
			listings[tags] = &listing{}
		}
	}
	return func(dir, tags string, tests bool, patterns ...string) ([]GoPackage, error) {
		l := listings[tags]
		one := len(patterns) == 1 && (patterns[0] == everyPackage) == tests && (tests || !strings.Contains(patterns[0], "..."))
		if l == nil || !one || !slices.ContainsFunc(modules[tags], func(m string) bool { return filepath.Join(repo, m) == dir }) {
			return lone(dir, tags, tests, patterns...)
		}
		l.once.Do(func() {
			var every []string
			dirs := map[string]string{}
			for _, m := range modules[tags] {
				pattern := "./" + filepath.ToSlash(m) + "/..."
				every = append(every, pattern)
				dirs[pattern] = filepath.Join(repo, m)
			}
			var pkgs []GoPackage
			if pkgs, l.err = all(repo, tags, true, every...); l.err == nil {
				l.w, l.err = indexListing(pkgs, dirs)
			}
		})
		if l.err != nil {
			return nil, l.err
		}
		pkgs, err := l.w.answer(dir, tests, patterns[0])
		if err != nil {
			return nil, fmt.Errorf("reuse: the Go packages in %s cannot be listed: %w", dir, err)
		}
		return pkgs, nil
	}
}

// workspaceListing is one listing over several modules.
type workspaceListing struct {
	pkgs   []GoPackage
	byPath map[string]GoPackage
	// unmatched is why a module's own pattern matched nothing, by the module's
	// directory.
	unmatched map[string]string
}

// indexListing is the listing pkgs of the modules whose directories dirs names
// by the pattern each was listed through. A pattern the go command cannot match
// (a directory it cannot read, a module go.work does not name) is a record
// named by the pattern, and that module's failure. Any other record a pattern
// matched that names no module can be laid to none, so it fails the whole
// listing.
func indexListing(pkgs []GoPackage, dirs map[string]string) (workspaceListing, error) {
	w := workspaceListing{pkgs: pkgs, byPath: make(map[string]GoPackage, len(pkgs)), unmatched: map[string]string{}}
	for _, p := range pkgs {
		if dir, ok := dirs[p.ImportPath]; ok {
			w.unmatched[dir] = p.unloaded()
			continue
		}
		if !p.DepOnly && p.Module == nil {
			return workspaceListing{}, fmt.Errorf("reuse: the listing of every Go module holds %s of no module: %s", p.ImportPath, p.unloaded())
		}
		w.byPath[p.ImportPath] = p
	}
	return w, nil
}

// answer is what listing the module in dir alone answers for pattern: every
// package of the module and their tests, or the one package pattern names,
// with all they import, in the listing's order. What it cannot answer truly is
// an error naming every package at fault, the tree's own (TreeFaultError) where
// it would be the lone listing's.
func (w workspaceListing) answer(dir string, tests bool, pattern string) ([]GoPackage, error) {
	stated, err := gowork.ReadStated(dir)
	if err != nil {
		return nil, err
	}
	if why, ok := w.unmatched[dir]; ok {
		return nil, treeFaultSaid(why, errors.New(why))
	}
	in := map[string]bool{}
	add := func(p GoPackage) {
		in[p.ImportPath] = true
		for _, dep := range p.Deps {
			in[dep] = true
		}
	}
	if tests {
		for _, p := range w.pkgs {
			// A package only another module imports (one under testdata) is no
			// match of the module's own pattern.
			if !p.DepOnly && p.Module != nil && p.Module.Dir == dir {
				add(p)
			}
		}
		// An empty answer would key a vet of the module on none of its source.
		if len(in) == 0 {
			return nil, fmt.Errorf("the listing holds no package of the module %s", stated.Path)
		}
	} else {
		name := gobuild.ImportPath(stated.Path, filepath.Clean(filepath.FromSlash(pattern)))
		p, ok := w.byPath[name]
		if !ok {
			return nil, fmt.Errorf("it holds no package %s", name)
		}
		add(p)
	}
	out := make([]GoPackage, 0, len(in))
	var problems, affected []error
	refused := map[string]bool{}
	for _, p := range w.pkgs {
		if !in[p.ImportPath] {
			continue
		}
		// The go command names the files a package's tests embed only for the
		// packages it lists the tests of: here every module's, alone this
		// module's.
		if !tests || p.Module == nil || p.Module.Dir != dir {
			p.TestEmbedFiles, p.XTestEmbedFiles = nil, nil
		}
		out = append(out, p)
		delete(in, p.ImportPath)
		if why := p.unloaded(); why != "" {
			// Every package importing a broken one is affected by it: only the
			// broken are named, unless the listing says none is.
			problem := treeFaultSaid(why, fmt.Errorf("%s: %s", p.ImportPath, why))
			if p.Error == nil {
				affected = append(affected, problem)
			} else {
				problems = append(problems, problem)
			}
			continue
		}
		if p.Standard {
			continue
		}
		if p.Module == nil {
			problems = append(problems, fmt.Errorf("%s is of no module", p.ImportPath))
			continue
		}
		m := p.Module
		if refused[m.Path] {
			continue
		}
		if err := stated.Check(gowork.Built{Path: m.Path, Version: m.Version, Dir: m.Dir, Sum: m.Sum, GoModSum: m.GoModSum}); err != nil {
			refused[m.Path] = true
			err = fmt.Errorf("it builds %s: %w", p.ImportPath, err)
			var unstated *gowork.UnstatedError
			if errors.As(err, &unstated) {
				err = &TreeFaultError{Err: err}
			}
			problems = append(problems, err)
		}
	}
	for _, name := range sortedKeys(in) {
		problems = append(problems, fmt.Errorf("it builds %s, which the listing does not hold", name))
	}
	if len(problems) == 0 {
		problems = affected
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return out, nil
}
