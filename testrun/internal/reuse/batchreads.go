package reuse

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/naming"
)

// A BATCH'S FILES SHARE ONE PROFILE, which allows what any of them declares,
// while each file is recorded under its own inputs. So the kernel never
// refuses a file a read that only a batch-mate declares, and the file's pass
// would be reused after that input changed. The unit's harness records every
// file's reads (testrun/vitest/file-reads.mjs), and a batch that passed with
// such a read fails here instead, whichever files it was cut with.
//
// EVERY FILE HAS A LINE, or the unit fails: vitest looks up the snapshots of
// every file with a test to run, and its reporter names each file with none
// (idleKind). The recorder knows the current file from vitest's own worker
// state, so a vitest that renamed it would otherwise record nothing and pass
// everything.
//
// WHAT IT DOES NOT SEE. A module's loading is vitest's main process's, never
// recorded: an import ImportGraph missed is refused by the profile only when no
// file of the batch reads it. Nor is what a child process reads, unless the
// helper that started it looks each file up itself, as the webkit pages' bundler
// does for what esbuild read (webapp/test/webkit/bundle.ts). And a module
// several files share loads once in a worker (isolate: false), so what it reads
// as it loads is the first file's, whichever ran first: the same defect fails
// one cut of the batch and passes another, until the read is declared.

// snapshotOf is where vitest keeps the snapshots of the test file at p. It
// looks there as every file starts, so a file's own inputs hold its snapshot
// when there is one, and a new one is a new input.
func snapshotOf(p string) string {
	return path.Join(path.Dir(p), "__snapshots__", path.Base(p)+".snap")
}

// fileRead is one line of a unit's record of its files' reads, both paths
// absolute.
type fileRead struct {
	File string `json:"file"`
	Kind string `json:"kind"`
	Path string `json:"path"`
}

// idleKind is the line vitest's reporter leaves for a file none of whose tests
// ran, each skipped or todo (testrun/vitest/items-reporter.mjs).
const idleKind = "idle"

// maxReadsNamed bounds how many reads a refusal names of one file. A failed
// unit shows only the end of its output, and a file that scans a tree makes
// hundreds: named one by one, they hid the other files at fault (2026-12-24).
const maxReadsNamed = 12

// checkBatchReads refuses every read, in the record at RECORD, that the batch's
// profile allowed and the reading file's own inputs do not hold. RAN are the
// members the recording process ran, which may be a part of the batch: the plan
// cuts a batch into several. DIR is the suite's directory, which its members'
// names are relative to, and both it and the reads are under REPO.
func checkBatchReads(repo, dir, record string, v UnitVerdict, ran []string) error {
	if len(ran) == 0 {
		return fmt.Errorf("reuse: %s ran a process that names none of its files", v.Label())
	}
	data, err := os.ReadFile(record)
	if err != nil {
		return fmt.Errorf("reuse: %s kept no record of what its files read: %w", v.Label(), err)
	}
	rel := func(p string) (string, error) {
		r, err := filepath.Rel(repo, p)
		if err != nil {
			return "", fmt.Errorf("reuse: %s's record of reads: %w", v.Label(), err)
		}
		return confine.Clean(filepath.ToSlash(r))
	}
	all, own := readsOf(v.Set), map[string]*allowedReads{}
	refused, recorded := map[string]map[string]bool{}, map[string]bool{}
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var r fileRead
		if err := json.Unmarshal(line, &r); err != nil {
			return fmt.Errorf("reuse: %s's record of reads has the line %q: %w", v.Label(), line, err)
		}
		member, err := filepath.Rel(dir, r.File)
		if err != nil {
			return fmt.Errorf("reuse: %s's record of reads: %w", v.Label(), err)
		}
		member = filepath.ToSlash(member)
		if own[member] == nil {
			set, ok := v.MemberSets[member]
			if !ok {
				return fmt.Errorf("reuse: %s's record of reads names %s, which is none of its files", v.Label(), r.File)
			}
			own[member] = readsOf(set)
		}
		recorded[member] = true
		if r.Kind == idleKind {
			continue
		}
		p, err := rel(r.Path)
		if err != nil {
			return err
		}
		if own, err := rel(snapshotOf(r.File)); err != nil {
			return err
		} else if p == own {
			continue
		}
		if inInstall(p) {
			continue
		}
		ownAllows, err := own[member].allow(r.Kind, p)
		if err != nil {
			return err
		}
		batchAllows, err := all.allow(r.Kind, p)
		if err != nil {
			return err
		}
		// A read no file of the batch declares was refused by every profile
		// the batch can run under, so no pass rests on what is there.
		if batchAllows && !ownAllows {
			if refused[member] == nil {
				refused[member] = map[string]bool{}
			}
			refused[member][fmt.Sprintf("%s (%s)", p, r.Kind)] = true
		}
	}
	for _, m := range ran {
		if !recorded[m] {
			return fmt.Errorf("reuse: %s's record of reads has no line for %s, which it ran: testrun/vitest/file-reads.mjs no longer sees which file vitest is on", v.Label(), m)
		}
	}
	if len(refused) == 0 {
		return nil
	}
	lines := make([]string, 0, len(refused))
	for _, member := range sortedKeys(refused) {
		lines = append(lines, member+" reads "+naming.First(maxReadsNamed, sortedKeys(refused[member])))
	}
	return fmt.Errorf("reuse: %d files of %s read what only another file of it declares, so a change to that would not rerun the file that reads it; declare each read under its file in the suite's Reuse.Units (testrun/roster):\n%s",
		len(lines), v.Label(), strings.Join(lines, "\n"))
}

// inInstall reports whether p lies in an installed node_modules. Git ignores
// every one, so no key holds what is in it, whichever file declares a tree
// around it, and a declaration would add nothing. A lookup of a package asks for
// one in each directory above the file, where mostly there is none.
func inInstall(p string) bool {
	return slices.Contains(strings.Split(p, "/"), "node_modules")
}

// allowedReads is what one input set's profile (confine.Profile) allows,
// indexed for a record of many reads.
type allowedReads struct {
	set *confine.InputSet
	// listed are the directories placed for their listing. above are the
	// directories above anything placed, whose metadata every lookup of it
	// reads.
	listed, above map[string]bool
}

func readsOf(set *confine.InputSet) *allowedReads {
	a := &allowedReads{set: set, listed: map[string]bool{}, above: map[string]bool{".": true}}
	for _, dirs := range [][]string{set.Dirs(), set.FlatDirs()} {
		for _, d := range dirs {
			a.listed[d] = true
		}
	}
	for _, placed := range [][]string{set.Files(), set.Texts(), set.Dirs(), set.FlatDirs(), set.Trees(), set.Generated()} {
		for _, p := range placed {
			for d := path.Dir(p); !a.above[d]; d = path.Dir(d) {
				a.above[d] = true
			}
		}
	}
	return a
}

// allow reports whether the profile allows a read of KIND at p: a file's
// content, a directory's listing, or a path's metadata.
func (a *allowedReads) allow(kind, p string) (bool, error) {
	switch kind {
	case "read":
		return a.set.Contains(p), nil
	case "list":
		return a.set.Contains(p) || a.listed[p], nil
	case "stat":
		return a.set.Contains(p) || a.listed[p] || a.above[p], nil
	}
	return false, fmt.Errorf("reuse: a read of the unknown kind %q", kind)
}
