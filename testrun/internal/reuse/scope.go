package reuse

import (
	"fmt"
	"path"

	"zettel/testrun/internal/confine"
	"zettel/testrun/roster"
)

// WHAT A NODE TOOL LOOKS FOR ABOVE THE CODE IT LOADS. A tool climbs from each
// source file to the root of the disk and takes what it finds on the way, so
// what is NOT there decides its outcome too. The kernel refuses a confined unit
// even the existence of a file outside its set, and these tools end at a
// refusal where they pass over a missing file. So every such path below the
// checkout's root is looked for here: a file that is there is an input, and
// one that is not may be seen to be absent, which the key holds
// (InputSet.AddAbsent). An install is no input (scope.add). Above the
// checkout's root nothing is keyed or refused, as no file outside it is.

// scopeFiles are looked for in every directory above a code file:
// package.json, which says how the file's modules resolve and what npm runs,
// and tsconfig.json, which says how Vite, esbuild and tsc compile it.
var scopeFiles = []string{"package.json", "tsconfig.json"}

// installDir is looked for beside each scope file, for a module or a command
// (npm puts every node_modules/.bin above it on PATH).
const installDir = "node_modules"

// knipIgnores is what knip looks for in every directory above anything it
// reads: the .gitignore that hides files from it.
const knipIgnores = ".gitignore"

// knipCheck is the unit of a Vitest suite that runs knip.
const knipCheck = "knip"

// runsNode reports whether a suite's units run node tools over the checkout.
func runsNode(s roster.Suite) bool {
	return s.Kind == roster.Vitest || s.Kind == roster.E2E || s.NpmDeps != "" || len(s.Reuse.Imports) > 0
}

// scope places what node tools look for.
type scope struct {
	graph *ImportGraph
	// made are the installs a run makes for some suite of the roster, by path.
	made map[string]bool
}

func newScope(d Deps, graph *ImportGraph) (*scope, error) {
	made := map[string]bool{}
	for _, s := range roster.Suites {
		if s.Reuse == nil {
			continue
		}
		for _, g := range s.Reuse.Generated {
			rel, _, err := RepoPath(d, g)
			if err != nil {
				return nil, fmt.Errorf("reuse: %s's generated trees: %w", s.Name, err)
			}
			if path.Base(rel) == installDir {
				made[rel] = true
			}
		}
	}
	return &scope{graph: graph, made: made}, nil
}

// add places what is looked for above the code of set: in every directory over
// a script file, a subtree or a flat directory of it. A directory placed for
// its listing alone holds nothing a tool loads, nor does a data file's: the
// shim's units list some 200 such directories, and looking in each made a
// batch's sandbox start at 1.7 CPU-s for 0.2 (2026-12-24).
//
// AN INSTALL THAT IS NOT DECLARED IS NEVER READ. One a run makes is refused
// whether or not it stands yet, so that which suite ran first decides nothing.
// Any other is known to be absent while it is, and refused once it is there,
// which moves the key: the unit no longer sees what its pass was given for.
func (s *scope) add(set *confine.InputSet) error {
	var code []string
	for _, f := range set.Files() {
		if scannedExts[path.Ext(f)] {
			code = append(code, f)
		}
	}
	for _, d := range confine.DirsAbove(code, set.Trees(), set.FlatDirs()) {
		for _, f := range scopeFiles {
			if err := s.graph.addLookup(set, path.Join(d, f)); err != nil {
				return err
			}
		}
		install := path.Join(d, installDir)
		if s.made[install] || set.Contains(install) {
			continue
		}
		if there, err := s.graph.exists(install); err != nil {
			return err
		} else if there {
			continue
		}
		if err := set.AddAbsent(install); err != nil {
			return err
		}
	}
	return nil
}

// addKnip places what knip alone looks for.
func (s *scope) addKnip(set *confine.InputSet) error {
	for _, d := range set.Above() {
		if err := s.graph.addLookup(set, path.Join(d, knipIgnores)); err != nil {
			return err
		}
	}
	return nil
}
