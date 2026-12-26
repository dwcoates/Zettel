package workspacestate

import (
	"errors"
	"fmt"
)

// EVERY SPACE IS ITS LEAD'S ROW (stage 1 of the spaces plan,
// docs/archive/PLAN-sidebar-spaces-and-leads.md, ruling B32). A subsection is the
// workspace that leads it (SpaceSubsection, SpaceOneShots), its id the lead's,
// its name the lead's name, its fold the lead's children fold, and its
// members the lead's quiet children. The repository's own space is the
// workspace on its main checkout, and every workspace filed in no subsection
// is that lead's quiet child.
//
// A LEAD IS A NORMAL WORKSPACE (B3), written in the same transaction as its
// space at its planned directory under `<repository>-worktrees`, owing that
// worktree (worktreeowed.go) until the daemon makes it through the ordinary
// create machinery.
//
// A SPACE ENDS BY CLOSING ITS LEAD like any workspace (closeLead): it stays
// findable as a closed workspace, and the worktree it made stands, as every
// closed workspace's does.

// ErrNoRepositoryLead is a repository whose own space has no lead: the
// workspace on its main checkout, registered with the repository itself, is
// missing. It is a broken store, never an ordinary answer.
var ErrNoRepositoryLead = errors.New("wsm: the repository has no lead of its own space")

// BuiltIn reports whether a space of this kind is a repository's BUILT-IN
// space: one the repository always has, made once with it and never removed,
// and drawn only while it holds a member (owner ruling, 2026-12-04). The
// one-shots space is one; the merge queue's is the other once every
// repository has one (stage 6 of the spaces plan).
func (k SpaceKind) BuiltIn() bool {
	return k == SpaceOneShots || k == SpaceMergeQueue
}

// ErrRepositoryLeadInSubsection refuses filing a repository's lead into a
// subsection: it leads the space every subsection sits in, so it can sit in
// none (a family's root is filed whole, so a placement that names a member of
// its family is refused too). It answers the arrangement's
// main_workspace_not_sortable arm (errors.Is), which the sidebar already
// draws. Nothing is written.
var ErrRepositoryLeadInSubsection = fmt.Errorf("wsm: a repository's lead never sits in a subsection: %w", ErrMainWorkspaceNotSortable)
