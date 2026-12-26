// Package confine is a unit's confinement: what it may read (InputSet), the
// seatbelt profile that refuses every other read inside a checkout (Profile),
// the environment it may see (ConfinedEnv), and the launcher that starts it
// under both (Command).
//
// EVERY KEYED UNIT'S KEY HOLDS THIS PACKAGE'S CODE (reuse.runnerCode), since
// it decides what a unit can observe: a change here reruns every unit. Nothing
// that does not decide that belongs here, and it imports no other package of
// the runner.
package confine

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// InputSet is what one suite reads from the checkout, every path relative to
// the repository root, slash-separated.
type InputSet struct {
	// files are regular files the suite reads; their contents are hashed.
	files map[string]bool
	// texts are files the suite reads as text, hashed by their bytes whatever
	// they are. A generated protobuf file placed any other way is keyed on the
	// symbols the suite's code names, which says nothing of a test that reads
	// the file's own lines.
	texts map[string]bool
	// dirs are directories the suite lists; the names and kinds of their
	// direct entries are hashed, and the entries themselves are not readable
	// unless placed some other way.
	dirs map[string]bool
	// flats are directories the suite reads FLAT: their listing and every
	// file directly in them, whatever it is named, but none of their
	// subdirectories. A Go package directory is one.
	flats map[string]bool
	// trees are subtrees the suite may read whole; every entry beneath one is
	// hashed.
	trees map[string]bool
	// generated are subtrees the suite's own run builds or installs before it
	// reads them. They are readable and never hashed: what is in them is a
	// function of hashed inputs (see roster.Reuse.Generated).
	generated map[string]bool
	// refused are paths the set's placements cover that the profile refuses
	// all the same: what git ignores, for a suite that reads sources alone
	// (roster.Reuse.SourcesOnly). No key reads an ignored path.
	refused map[string]bool
	// absent are paths the suite's tools look for that are not there. A unit
	// may see so, there and beneath; everywhere else a path outside the set
	// is refused whether or not it exists. No key names them, so whoever
	// derives the set looks for each one and places it otherwise once it is
	// there, and whoever records a pass looks again: one that appeared while
	// the unit ran is an input that moved.
	absent map[string]bool
	// unread are file name suffixes whose files the suite's subtrees hold and
	// no unit reads. Their names are keyed with the listings; their contents
	// are not, and are refused.
	unread map[string]bool
}

// NewInputSet is an empty set.
func NewInputSet() *InputSet {
	return &InputSet{files: map[string]bool{}, texts: map[string]bool{}, dirs: map[string]bool{}, flats: map[string]bool{}, trees: map[string]bool{}, generated: map[string]bool{}, refused: map[string]bool{}, absent: map[string]bool{}, unread: map[string]bool{}}
}

// Clean checks one repository-relative path and normalizes it. A path that
// escapes the checkout or is absolute is a caller's bug.
func Clean(p string) (string, error) {
	c := path.Clean(p)
	if p == "" || path.IsAbs(c) || c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("confine: %q is not a path inside the checkout", p)
	}
	return c, nil
}

// AddFile places one file.
func (s *InputSet) AddFile(p string) error { return s.add(s.files, p) }

// AddText places one file the suite reads as text.
func (s *InputSet) AddText(p string) error { return s.add(s.texts, p) }

// AddDir places one directory's listing.
func (s *InputSet) AddDir(p string) error { return s.add(s.dirs, p) }

// AddFlatDir places a directory's listing and every file directly in it.
func (s *InputSet) AddFlatDir(p string) error { return s.add(s.flats, p) }

// AddTree places a whole subtree.
func (s *InputSet) AddTree(p string) error { return s.add(s.trees, p) }

// AddGenerated places a subtree the suite's own run produces.
func (s *InputSet) AddGenerated(p string) error { return s.add(s.generated, p) }

// AddAbsent places a path that is looked for and is not there.
func (s *InputSet) AddAbsent(p string) error { return s.add(s.absent, p) }

// Absent lists the paths looked for and not there, sorted.
func (s *InputSet) Absent() []string { return sorted(s.absent) }

// AddUnread leaves the contents of every regular file whose name ends in
// suffix (".md") out of the subtrees placed: neither keyed nor readable.
func (s *InputSet) AddUnread(suffix string) error {
	if len(suffix) < 2 || suffix[0] != '.' || strings.ContainsAny(suffix, `/"`) {
		return fmt.Errorf("confine: %q is no file name suffix, as \".md\" is", suffix)
	}
	s.unread[suffix] = true
	return nil
}

// Unread lists the suffixes left out of the subtrees, sorted.
func (s *InputSet) Unread() []string { return sorted(s.unread) }

// isUnread reports whether p's name ends in a suffix left out.
func (s *InputSet) isUnread(p string) bool {
	for suffix := range s.unread {
		if strings.HasSuffix(p, suffix) {
			return true
		}
	}
	return false
}

// Above is every directory above anything the set places, the checkout's root
// among them.
func (s *InputSet) Above() []string {
	var placed [][]string
	for _, m := range []map[string]bool{s.files, s.texts, s.dirs, s.flats, s.trees, s.generated} {
		placed = append(placed, sorted(m))
	}
	return DirsAbove(placed...)
}

// DirsAbove is every directory above any of the paths, sorted, the checkout's
// root among them.
func DirsAbove(paths ...[]string) []string {
	above := map[string]bool{".": true}
	for _, ps := range paths {
		for _, p := range ps {
			for d := path.Dir(p); !above[d]; d = path.Dir(d) {
				above[d] = true
			}
		}
	}
	return sorted(above)
}

func sorted(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for p := range m {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// Refuse refuses every read of what git ignores, whatever placement covers
// it.
func (s *InputSet) Refuse(ignored []string) error {
	for _, p := range ignored {
		if err := s.add(s.refused, strings.TrimSuffix(p, "/")); err != nil {
			return err
		}
	}
	return nil
}

// Refused lists the paths the profile refuses within the placements, sorted.
func (s *InputSet) Refused() []string { return sorted(s.refused) }

func (s *InputSet) add(m map[string]bool, p string) error {
	c, err := Clean(p)
	if err != nil {
		return err
	}
	m[c] = true
	return nil
}

// Under reports whether p is root or beneath it.
func Under(p, root string) bool {
	return root == "." || p == root || strings.HasPrefix(p, root+"/")
}

// coveredBy reports whether p sits in one of the subtrees of m.
func coveredBy(p string, m map[string]bool) bool {
	for root := range m {
		if Under(p, root) {
			return true
		}
	}
	return false
}

// Contains reports whether the suite may read the file at p: it is placed
// itself, or it sits in a placed subtree.
func (s *InputSet) Contains(p string) bool {
	return s.files[p] || s.texts[p] || s.flats[path.Dir(p)] || coveredBy(p, s.trees) && !s.isUnread(p) || coveredBy(p, s.generated)
}

// KnownAbsent reports whether the suite may see that nothing is at p.
func (s *InputSet) KnownAbsent(p string) bool {
	for ; p != "." && p != "/"; p = path.Dir(p) {
		if s.absent[p] {
			return true
		}
	}
	return false
}

// Size is how many paths the set places, before subtrees are expanded.
func (s *InputSet) Size() int {
	return len(s.files) + len(s.texts) + len(s.dirs) + len(s.flats) + len(s.trees) + len(s.generated)
}

// Files, Dirs, FlatDirs, Trees and Generated list each kind of placement,
// sorted, with anything a broader placement already covers left out.
func (s *InputSet) Files() []string {
	var out []string
	for _, f := range s.sortedOutsideTrees(s.files) {
		if !s.flats[path.Dir(f)] {
			out = append(out, f)
		}
	}
	return out
}

// Texts lists every file placed as text, sorted, a broader placement's own
// among them: that placement may key the file by less than its bytes.
func (s *InputSet) Texts() []string { return sorted(s.texts) }

// Dirs lists the directories placed for their listing alone.
func (s *InputSet) Dirs() []string {
	var out []string
	for _, d := range s.sortedOutsideTrees(s.dirs) {
		if !s.flats[d] {
			out = append(out, d)
		}
	}
	return out
}

// FlatDirs lists the directories placed flat.
func (s *InputSet) FlatDirs() []string { return s.sortedOutsideTrees(s.flats) }

// Trees lists the hashed subtrees that no other placed subtree contains.
func (s *InputSet) Trees() []string { return outermost(s.trees, s.generated) }

// Generated lists the unhashed subtrees that no hashed subtree contains.
func (s *InputSet) Generated() []string { return outermost(s.generated, nil) }

func (s *InputSet) sortedOutsideTrees(m map[string]bool) []string {
	var out []string
	for p := range m {
		if !coveredBy(p, s.trees) && !coveredBy(p, s.generated) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// outermost lists the roots of m that no OTHER root of m, and no root of
// shadow, contains.
func outermost(m, shadow map[string]bool) []string {
	var out []string
	for p := range m {
		inner := false
		for q := range m {
			if q != p && Under(p, q) {
				inner = true
				break
			}
		}
		if !inner && !coveredBy(p, shadow) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// Overlap names a hashed placement inside a generated subtree: a path cannot
// be both something the run produces and something the key fixes, so such a
// set is a roster bug. (A generated subtree INSIDE a hashed one is fine: the
// hash walk skips it.)
func (s *InputSet) Overlap() error {
	for g := range s.generated {
		for _, m := range []map[string]bool{s.files, s.texts, s.dirs, s.flats, s.trees} {
			for p := range m {
				if Under(p, g) {
					return fmt.Errorf("confine: %s is both generated by the run and a hashed input", p)
				}
			}
		}
	}
	return nil
}

// AddAll places every placement of o in s.
func (s *InputSet) AddAll(o *InputSet) {
	for _, pair := range [][2]map[string]bool{{s.files, o.files}, {s.texts, o.texts}, {s.dirs, o.dirs}, {s.flats, o.flats}, {s.trees, o.trees}, {s.generated, o.generated}, {s.refused, o.refused}, {s.absent, o.absent}, {s.unread, o.unread}} {
		for p := range pair[1] {
			pair[0][p] = true
		}
	}
}
