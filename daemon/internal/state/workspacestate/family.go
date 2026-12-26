package workspacestate

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	idspkg "zettel/daemon/internal/ids"
)

// A FAMILY STAYS IN ONE LIST OF THE ROSTER (zettel.v1 family.proto). A
// child workspace merges into its parent's worktree and is drawn and tabbed
// right after it, so a parent never leaves the Open section while a child is
// open, and no open child is made under a parent outside it. The rules, each
// checked here IN THE SAME TRANSACTION AS THE WRITE IT GUARDS, so no race
// between a parent's close and a child's creation can leave an open child
// under a closed parent:
//
//   - A WORKSPACE WITH OPEN CHILDREN STAYS OPEN (refuseOpenChildren): it is
//     not closed by the user or an agent (MarkFinished), or
//     queued for a merge whose landing closes it (requestMerge). An open
//     workspace whose merge LANDS INTO it (Workspace.LandsInto) holds it open
//     the same way, child or not: its branch is where that work goes.
//   - A CHILD IS ONLY EVER OPEN UNDER AN OPEN PARENT (requireOpenParent): it
//     is not registered (RegisterWorkspace), re-parented (SetParent),
//     re-opened (Reopen) or shown (SetBacklogged) under a parent that is backlogged,
//     closed, or CLOSING (a merge waiting in its queue closes it on landing).
//
// A BACKLOGGED WORKSPACE IS NO ONE'S CHILD: moving a workspace into the
// backlog clears its parent for good (backlogRow, owner ruling 2026-12-01),
// so a hidden former child never holds its former parent open. A row hidden
// behind the rules' back that still names a parent counts as open, as any
// open descendant does. A HIDE OF A PARENT HIDES ITS OPEN FAMILY WITH IT
// (HideFamily), and its show brings back the members that hide took
// (ShowFamily); only the store's own SetBacklogged still refuses a parent
// with open children.
//
// The daemon's own closes (CloseByMerge, CloseByDaemon) are not refused: they
// record what already happened (a branch landed, a directory vanished). A
// family that broke the rules before they existed keeps drawing by the old
// rule: an open workspace whose parent is not open takes its parent's place
// (resolve/sidebar's openTree).

// FamilyRef names one workspace in a family refusal: its id, its dir and its
// name, as the registry holds them.
type FamilyRef struct {
	ID  idspkg.WorkspaceID
	Dir string
	// Name is the workspace's name, which every sentence a refusal is stated
	// in names it by: an id identifies nothing to a reader.
	Name string
}

// String names the workspace for a sentence: its name, then its id.
func (r FamilyRef) String() string {
	return fmt.Sprintf("%s (%s)", r.Name, r.ID)
}

// HasOpenChildrenError refuses a write that would take Parent out of the Open
// section while Children are open. Nothing was written.
type HasOpenChildrenError struct {
	// Parent is the workspace the write would have taken out of Open.
	Parent FamilyRef
	// Children is every open descendant of Parent, backlogged ones included, in
	// place order. Empty only when LandingInto is not.
	Children []FamilyRef
	// LandingInto is every open workspace, not among Children, whose merge
	// lands into Parent's branch, in place order. Empty only when Children is
	// not.
	LandingInto []FamilyRef
}

// Error implements error.
func (e *HasOpenChildrenError) Error() string {
	names := make([]string, 0, len(e.Children)+len(e.LandingInto))
	for _, ref := range append(slices.Clone(e.Children), e.LandingInto...) {
		names = append(names, ref.String())
	}
	return fmt.Sprintf("wsm: workspace %s still has open children or workspaces landing into it: %s", e.Parent, strings.Join(names, ", "))
}

// ParentState is why a parent is not open.
type ParentState int

// The states ParentNotOpenError names.
const (
	// ParentBacklogged is a parent in the backlog, or a hidden merge
	// workspace.
	ParentBacklogged ParentState = iota + 1
	// ParentFinished is a finished parent.
	ParentFinished
	// ParentFinishing is an open parent a merge waiting in its repository's
	// queue finishes once it lands.
	ParentFinishing
)

// String names the state for records, as the contract's arm does.
func (s ParentState) String() string {
	switch s {
	case ParentBacklogged:
		return "backlogged"
	case ParentFinished:
		return "finished"
	case ParentFinishing:
		return "finishing"
	}
	return fmt.Sprintf("ParentState(%d)", int(s))
}

// ParentNotOpenError refuses a write that would make an open child of a
// parent outside the Open section. Nothing was written.
type ParentNotOpenError struct {
	// Parent is the parent that blocks the write.
	Parent FamilyRef
	// State is why it is not open.
	State ParentState
}

// Error implements error.
func (e *ParentNotOpenError) Error() string {
	return fmt.Sprintf("wsm: parent %s is %s", e.Parent, e.State)
}

// IsFamilyRefusal reports whether err is one of the family rules refusing a
// write: an answer to what was asked, never a store failure.
func IsFamilyRefusal(err error) bool {
	var children *HasOpenChildrenError
	var parent *ParentNotOpenError
	return errors.As(err, &children) || errors.As(err, &parent) || errors.Is(err, ErrRepositoryLeadStaysOpen)
}

// ErrRepositoryLeadStaysOpen refuses taking a repository's lead out of the
// Open section: a repository's lead is never backlogged or closed, whoever
// asks (owner ruling, 2026-12-05). A repository is put away by folding its
// section, which keeps its lead open. The database refuses it too
// (repositoryLeadStaysOpenDDL), so no write that misses this rule can store
// one.
var ErrRepositoryLeadStaysOpen = errors.New("wsm: a repository's lead is never backlogged or closed")

// ChildrenPolicy is what a user's or an agent's finish does with the
// workspace's open family (zettel.v1.FinishWorkspaceDelivered
// .deparent_children).
type ChildrenPolicy int

// The policies a finish names.
const (
	// ChildrenHold is the finish every build before the policy made: an open
	// descendant, or an open workspace landing into the workspace, holds it
	// open (refuseOpenChildren), so the finish is refused or waits.
	ChildrenHold ChildrenPolicy = iota
	// ChildrenDeparent finishes the workspace alone: its open children stay
	// open and lose their parent, each filed in its repository's own space
	// with no parent and followed by nobody (deparentOpenChildren). A
	// workspace landing into the finished one KEEPS that landing, and its own
	// landing is refused from then on (refuseFinishedLandingTarget).
	ChildrenDeparent
)

// String names the policy for records.
func (p ChildrenPolicy) String() string {
	switch p {
	case ChildrenHold:
		return "hold"
	case ChildrenDeparent:
		return "deparent"
	}
	return fmt.Sprintf("ChildrenPolicy(%d)", int(p))
}
