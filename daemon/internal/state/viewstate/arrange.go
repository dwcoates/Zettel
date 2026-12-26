package viewstate

import (
	"errors"
	"fmt"
	"slices"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/workspacestate"
)

// ErrUnknownSubsection is a subsection id no subsection carries. It wraps
// ErrNotFound, so a caller asking only "was it there" still reads it.
var ErrUnknownSubsection = fmt.Errorf("wsm: unknown subsection: %w", state.ErrNotFound)

// UnknownSubsectionError names the subsection id no subsection carries. It is
// ErrUnknownSubsection (and so ErrNotFound) to errors.Is.
type UnknownSubsectionError struct {
	ID ids.SubsectionID
}

func (e *UnknownSubsectionError) Error() string {
	return fmt.Sprintf("wsm: subsection %s: %v", e.ID, ErrUnknownSubsection)
}

// Unwrap makes the error ErrUnknownSubsection to errors.Is.
func (e *UnknownSubsectionError) Unwrap() error { return ErrUnknownSubsection }

// ErrUnknownRepository is a repository id no repository carries. It wraps
// ErrNotFound, as ErrUnknownSubsection does.
var ErrUnknownRepository = fmt.Errorf("wsm: unknown repository: %w", state.ErrNotFound)

// ErrOtherRepository refuses an arrangement that relates two things of
// different repositories: a subsection placed before another repository's,
// a workspace put into another repository's subsection, or a workspace moved
// onto another repository's place. Nothing is written.
var ErrOtherRepository = errors.New("wsm: the arrangement relates two repositories")

// ErrAnchorElsewhere refuses placing a workspace before one that does not
// sit in the destination (or that moves with it). Nothing is written.
var ErrAnchorElsewhere = errors.New("wsm: the workspace to place before is not in the destination")

// ErrRowsBeforeSubsections refuses an arrangement asked for that would stand
// a subsection before one of its repository's loose rows: a subsection moved
// before a root in no subsection, or a root placed in no subsection before
// any subsection but the first (before the first is the end of the loose
// rows). A repository always draws its loose rows before all its subsections
// (walk.go). Nothing is written.
var ErrRowsBeforeSubsections = errors.New("wsm: a repository's own workspaces stand above its subsections")

// ErrNotSiblings refuses moving a workspace onto the tab of one that is not
// its sibling: one top-level and the other a child, or children of two
// parents. A child's tab always follows its parent's family, so there is no
// such tab to take. Nothing is written.
var ErrNotSiblings = errors.New("wsm: the two workspaces are not siblings")

// ErrNotAChild refuses a child move naming a top-level workspace, which has
// no parent whose children it could be reordered among. Nothing is written.
var ErrNotAChild = errors.New("wsm: the workspace is top-level, so it has no siblings to move among")

// AnchorField is an anchor as a log field.
func AnchorField(at Anchor) string {
	switch a := at.(type) {
	case BeforeWorkspace:
		return "before workspace " + string(a.ID)
	case BeforeSubsection:
		return "before subsection " + string(a.ID)
	case AtEnd:
		return "end"
	default:
		return fmt.Sprintf("unknown anchor %T", at)
	}
}

// Arrangement is the registry the roster's repository grouping and the tab
// bar are drawn from, READ AS ONE SNAPSHOT: every subsection a workspace
// names is among Subsections, and every repository a workspace or a
// subsection names is among Repositories. Read separately, a subsection
// deleted between two reads would leave a workspace naming one the list no
// longer holds.
type Arrangement struct {
	// Workspaces are the roster's members: every workspace but the space
	// leads (listRosterMembers), each drawn as a row of its space.
	Workspaces   []workspacestate.Workspace
	Repositories []workspacestate.Repository
	Subsections  []workspacestate.Subsection
	// SpaceLeads are the open leads of the subsections and the one-shots
	// spaces (listSpaceLeads), read apart from Workspaces so the roster draws
	// each as its space's header (RosterWorkspaces). The registry's one
	// listing, ListWorkspaces, carries them among every other workspace.
	SpaceLeads []workspacestate.Workspace
	// RepositoryBlocks are every parent's arranged block order
	// (repositoryblocks.go).
	RepositoryBlocks []RepositoryBlock
	// QueueMediators are the mediators every merge queue's batches still hold
	// (mergestate.QueueBatching.Mediators), which stand in their queue's space.
	QueueMediators []ids.WorkspaceID
	// Revision is the registry's revision in this snapshot
	// (registryrevision.go). A registry read made of this arrangement and of
	// reads after it holds every write up to this revision, and may hold later
	// ones.
	Revision int64
}

// RosterWorkspaces answers every workspace the roster draws: the members and
// the leads of the subsections and the one-shots spaces, each lead drawn as
// its space's header. It is THE ONE composition of the roster's
// workspaces from an arrangement, so every reader of the roster's tree (the
// roster itself, the tab bar's folds at boot) builds it over the same set.
func (a Arrangement) RosterWorkspaces() []workspacestate.Workspace {
	return append(slices.Clone(a.Workspaces), a.SpaceLeads...)
}
