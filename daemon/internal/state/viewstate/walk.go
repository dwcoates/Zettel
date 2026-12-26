package viewstate

import (
	"slices"
	"sort"

	idspkg "zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

// Anchor is where an arrangement puts something among a list's entries:
// BeforeWorkspace, BeforeSubsection, or AtEnd.
type Anchor interface{ anchor() }

// BeforeWorkspace is just before root workspace ID.
type BeforeWorkspace struct{ ID idspkg.WorkspaceID }

// BeforeSubsection is just before subsection ID.
type BeforeSubsection struct{ ID idspkg.SubsectionID }

// AtEnd is after every entry of the list.
type AtEnd struct{}

func (BeforeWorkspace) anchor() {}

func (BeforeSubsection) anchor() {}

func (AtEnd) anchor() {}

// WalkEntry is one entry of a repository's walk: a root in no subsection
// (Subsection nil), or a subsection.
type WalkEntry[R any] struct {
	Root       R
	Subsection *workspacestate.Subsection
}

// Walk orders ROOTS, one repository's roots in no subsection, and SUBS, its
// subsections, into the repository's walk: the roots in ascending PLACE,
// then the subsections in ascending Place. THE ONE STATEMENT OF THE ORDER:
// the store's writes and the roster's drawing both read it here. It sorts
// copies.
func Walk[R any](roots []R, place func(R) int64, subs []workspacestate.Subsection) []WalkEntry[R] {
	rs := slices.Clone(roots)
	sort.SliceStable(rs, func(i, j int) bool { return place(rs[i]) < place(rs[j]) })
	ss := slices.Clone(subs)
	sort.SliceStable(ss, func(i, j int) bool { return ss[i].Place < ss[j].Place })
	out := make([]WalkEntry[R], 0, len(rs)+len(ss))
	for _, r := range rs {
		out = append(out, WalkEntry[R]{Root: r})
	}
	for k := range ss {
		out = append(out, WalkEntry[R]{Subsection: &ss[k]})
	}
	return out
}
