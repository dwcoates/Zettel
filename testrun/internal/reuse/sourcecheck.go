package reuse

import (
	"fmt"
	"slices"
	"strings"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/suites"
	"zettel/testrun/roster"
)

// SOURCE CHECKS. Each source is its own unit, named by its path and checked in
// a sandbox of its own. It reads the script, itself, and what its check reads
// through it, which the scan of its language finds.

// sourceReads answers every file of the checkout a source's check reads
// (repository-relative, sorted), itself included, by the source's language.
var sourceReads = map[roster.Language]func(repo, file string) ([]string, error){
	roster.Elisp: elispCompileReads,
	roster.Shell: shellReads,
}

func deriveSourceCheck(k unitKeyer, u suites.Units) ([]Unit, error) {
	d, s := k.d, k.s
	reads, ok := sourceReads[s.Sources.Language]
	if !ok {
		return nil, fmt.Errorf("reuse: %s checks sources in the unknown language %d", s.Name, s.Sources.Language)
	}
	b := newUnitBuilder(s)
	if len(u.Atomic) > 0 {
		return nil, fmt.Errorf("reuse: %s's unit %s is no batch of sources", s.Name, u.Atomic[0].ID)
	}
	for _, sp := range u.Splits {
		batch, ok := strings.CutPrefix(sp.Group, s.Name+"/")
		if !ok || batch == "" {
			return nil, fmt.Errorf("reuse: %q is no batch group of %s", sp.Group, s.Name)
		}
		if len(sp.Items) != 1 {
			return nil, fmt.Errorf("reuse: %s checks %s in one sandbox: each source is keyed on what it alone may read", s.Name, strings.Join(sp.Items, ", "))
		}
		f := sp.Items[0]
		if !slices.ContainsFunc(s.Sources.Dirs, func(dir string) bool { return strings.HasPrefix(f, dir) }) {
			return nil, fmt.Errorf("reuse: %s checks %s, which lies in none of %s", s.Name, f, strings.Join(s.Sources.Dirs, ", "))
		}
		if err := b.batch(batch, sp); err != nil {
			return nil, err
		}
	}
	for _, name := range b.order {
		unit := b.units[name]
		if unit.Never != "" {
			continue
		}
		common, err := declaredSet(d, s, name)
		if err != nil {
			return nil, err
		}
		if err := placeRosterPath(d, common, s.Path, false); err != nil {
			return nil, err
		}
		if err := b.keyMembers(k, unit, common, func(own *confine.InputSet, m string) error {
			files, err := reads(d.Repo, m)
			if err != nil {
				return err
			}
			for _, f := range files {
				if err := own.AddFile(f); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return b.list(), nil
}
