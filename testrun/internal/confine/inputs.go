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
	// is refused whether or not it exists. A key holds that nothing is there,
	// so what appears moves it.
	absent map[string]bool
	// markdown are subtrees whose documents (IsDocument) the suite reads as
	// data wherever a subtree or a flat directory of the set holds them. They
	// place nothing.
	markdown map[string]bool
}

// documentSuffix ends the name of a document.
const documentSuffix = ".md"

// IsDocument reports whether p is named as a Markdown document.
//
// A DOCUMENT IS PROSE UNTIL SOMETHING SAYS IT IS READ. A directory placed whole
// (AddTree) or flat (AddFlatDir) holds its documents by name and executable bit
// alone: their contents are neither keyed nor readable. Those of one placed by
// its own path (AddFile, AddText), beneath an AddMarkdown directory, or in a
// generated subtree are.
func IsDocument(p string) bool { return strings.HasSuffix(p, documentSuffix) }

// NewInputSet is an empty set.
func NewInputSet() *InputSet {
	return &InputSet{files: map[string]bool{}, texts: map[string]bool{}, dirs: map[string]bool{}, flats: map[string]bool{}, trees: map[string]bool{}, generated: map[string]bool{}, refused: map[string]bool{}, absent: map[string]bool{}, markdown: map[string]bool{}}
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

// AddMarkdown says that the documents beneath p are data to the suite, wherever
// one of its subtrees or flat directories holds them.
func (s *InputSet) AddMarkdown(p string) error { return s.add(s.markdown, p) }

// Markdown lists the subtrees whose documents are data, sorted, with any that
// another holds left out.
func (s *InputSet) Markdown() []string { return outermost(s.markdown, nil) }

// LeavesUnread reports whether the directories placed hold p by its name alone:
// it is a document, and no AddMarkdown directory holds it. One placed by its own
// path, or in a generated subtree, is read all the same (Contains).
func (s *InputSet) LeavesUnread(p string) bool { return IsDocument(p) && !coveredBy(p, s.markdown) }

// MarkdownRead is where the documents the set's directories let be read lie:
// subtrees, and directories whose own files alone are placed.
func (s *InputSet) MarkdownRead() (trees, flats []string) {
	read := map[string]bool{}
	for m := range s.markdown {
		for t := range s.trees {
			switch {
			case Under(m, t):
				read[m] = true
			case Under(t, m):
				read[t] = true
			}
		}
	}
	for _, f := range s.FlatDirs() {
		if coveredBy(f, s.markdown) {
			flats = append(flats, f)
		}
	}
	return outermost(read, nil), flats
}

// ReadsMarkdownOf reports whether a directory of the set holds what lies beneath
// dir, or a part of it, so that AddMarkdown(dir) lets something be read.
func (s *InputSet) ReadsMarkdownOf(dir string) bool {
	for t := range s.trees {
		if Under(dir, t) || Under(t, dir) {
			return true
		}
	}
	for f := range s.flats {
		if Under(f, dir) {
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
// itself, or a placed directory holds it and does not leave it unread.
func (s *InputSet) Contains(p string) bool {
	return s.files[p] || s.texts[p] || coveredBy(p, s.generated) || s.inDirs(p) && !s.LeavesUnread(p)
}

// Holds reports whether the set places p at all: the suite may read it, or sees
// its name in a directory placed and may look at what it is.
func (s *InputSet) Holds(p string) bool { return s.inDirs(p) || s.Contains(p) }

// inDirs reports whether a hashed directory of the set holds p.
func (s *InputSet) inDirs(p string) bool { return s.flats[path.Dir(p)] || coveredBy(p, s.trees) }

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
// sorted, with anything a broader placement already covers left out. A document
// that the directory holding it leaves unread is covered by none.
func (s *InputSet) Files() []string {
	var out []string
	for _, f := range sorted(s.files) {
		if !coveredBy(f, s.generated) && (!s.inDirs(f) || s.LeavesUnread(f)) {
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
	for _, pair := range [][2]map[string]bool{{s.files, o.files}, {s.texts, o.texts}, {s.dirs, o.dirs}, {s.flats, o.flats}, {s.trees, o.trees}, {s.generated, o.generated}, {s.refused, o.refused}, {s.absent, o.absent}, {s.markdown, o.markdown}} {
		for p := range pair[1] {
			pair[0][p] = true
		}
	}
}
