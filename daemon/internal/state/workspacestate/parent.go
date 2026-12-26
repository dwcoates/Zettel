package workspacestate

import (
	"errors"
	"fmt"

	"zettel/daemon/internal/ids"
)

// THE PARENT AND THE MERGE TARGET ARE TWO FACTS, CHANGED TOGETHER. A
// workspace's recorded parent (workspaces.parent_id) is its relationship: a
// child's parent coordinates it and the roster nests it there; no parent makes
// it a peer. Its creation job's target directory (creation_jobs.target_dir) is
// where its merge lands (zettel.v1.WorkspaceLandingTarget). A retarget writes
// both in ONE transaction, so one notice says both, and the workspace the merge
// lands into is read back from the target directory (Workspace.LandsInto),
// never stored a second time.
//
// A RETARGET THAT RESTATES THE LANDING RECORDS GEOMETRY THAT WAS MISSING. A
// workspace with no creation job (registered by the editor, or stranded by a
// create cut short before its job was keyed to it) has no merge geometry, and
// geometry is never inferred (merge.orchestrator.layoutFor). A retarget that
// NAMES where the workspace lands is the explicit statement it lacked: the job
// is recorded from it, the workspace's own branch and worktree as its source,
// in the same transaction as the retarget (LayoutOriginRestatedLanding). A
// retarget that keeps the landing it does not name still refuses
// (ParentNoMergeLayout), since there is nothing to keep.
//
// A RETARGET KEEPS THE LANDING IT DOES NOT NAME. The workspace's branch was
// cut from where it lands now; moving the landing because the relationship
// changed would merge that branch into one it was never cut from. Only a
// create applies the relationship's default, because a create cuts the
// branch.

// ParentRefusal is why SetParent refused a retarget. Each is the answer to
// what was asked, never a store failure, and changes nothing.
type ParentRefusal int

// The refusals SetParent answers.
const (
	// ParentUnknown is a new parent the registry does not hold.
	ParentUnknown ParentRefusal = iota + 1
	// ParentCycle is a new parent that is the workspace or one of its
	// descendants.
	ParentCycle
	// ParentNoMergeLayout is a workspace with no creation job whose retarget
	// does not restate where it lands, or that cannot be given one at all:
	// its repository's main workspace, a workspace of a kind git does not
	// describe, or one with no branch checked out.
	ParentNoMergeLayout
	// ParentUnknownLandingTarget is a workspace to land into that the
	// registry does not hold, that is of another repository, or that is the
	// workspace itself or lands into it, directly or through others.
	ParentUnknownLandingTarget
)

// String names the refusal for records.
func (r ParentRefusal) String() string {
	switch r {
	case ParentUnknown:
		return "unknown_parent"
	case ParentCycle:
		return "cycle"
	case ParentNoMergeLayout:
		return "no_merge_layout"
	case ParentUnknownLandingTarget:
		return "unknown_landing_target"
	}
	return fmt.Sprintf("ParentRefusal(%d)", int(r))
}

// ParentRefusedError is SetParent's refusal.
type ParentRefusedError struct {
	// Refusal is why.
	Refusal ParentRefusal
	// Workspace is the workspace whose parent was asked to change.
	Workspace ids.WorkspaceID
	// Asked is the retarget asked for.
	Asked Retarget
}

// Error implements error.
func (e *ParentRefusedError) Error() string {
	return fmt.Sprintf("wsm: workspace %s cannot be retargeted (%s): %s", e.Workspace, e.Asked, e.Refusal)
}

// Retarget is what a retarget asks for: the relationship to leave the
// workspace in, and where its merge lands from now on.
type Retarget struct {
	// KeepParent leaves the recorded parent as it stands; Parent is then
	// ignored.
	KeepParent bool
	// Parent is the new parent, nil to make the workspace a top-level peer.
	Parent *ids.WorkspaceID
	// Asker is the workspace whose agent asked, nil for the user. A new
	// parent follows the workspace only when it is the Asker, adopting the
	// workspace under itself (parentfollows.go); a kept parent keeps what it
	// followed.
	Asker *ids.WorkspaceID
	// Landing is where the merge lands from now on, nil to keep where it
	// lands now.
	Landing *LandingChoice
}

// LandingChoice is an explicit landing target.
type LandingChoice struct {
	// Into is the workspace landed into, nil for the primary branch.
	Into *ids.WorkspaceID
}

// String spells the retarget for records.
func (r Retarget) String() string {
	parent := "top-level"
	switch {
	case r.KeepParent:
		parent = "parent unchanged"
	case r.Parent != nil:
		parent = "parent " + string(*r.Parent)
	}
	landing := "landing kept"
	if r.Landing != nil {
		landing = "landing on the primary branch"
		if r.Landing.Into != nil {
			landing = "landing into " + string(*r.Landing.Into)
		}
	}
	return parent + ", " + landing
}

// ToParent is the retarget that makes PARENT (nil: none) the workspace's
// parent and keeps where it lands.
func ToParent(parent *ids.WorkspaceID) Retarget { return Retarget{Parent: parent} }

// AsParentRefused answers err's ParentRefusedError, if it carries one.
func AsParentRefused(err error) (*ParentRefusedError, bool) {
	var refused *ParentRefusedError
	if errors.As(err, &refused) {
		return refused, true
	}
	return nil, false
}

// MergeTarget is one side of a retarget: the recorded parent and the
// checkout the merge lands in.
type MergeTarget struct {
	// Parent is the recorded parent, nil for top-level.
	Parent *ids.WorkspaceID
	// ParentFollows is whether Parent follows the workspace
	// (parentfollows.go).
	ParentFollows bool
	// ParentName is the parent's display name, empty for top-level.
	ParentName string
	// Dir is the checkout the merge lands in: a workspace's worktree, or the
	// repository's main checkout.
	Dir string
	// LandsInto is the workspace whose worktree Dir is, nil when Dir is the
	// repository's main checkout.
	LandsInto *ids.WorkspaceID
	// LandsIntoName is LandsInto's display name, empty when it is nil.
	LandsIntoName string
	// CrossRepository is a Parent of another repository than the workspace's:
	// the workspace nests under it and it owns the workspace, but no branch
	// crosses repositories, so the merge can only land in the workspace's own
	// repository.
	CrossRepository bool
	// DefaultBranch is the repository's default branch, which a top-level
	// workspace's merge lands on.
	DefaultBranch string
	// Unrecorded is a side with no merge geometry at all: the Before of a
	// retarget that recorded the workspace's first creation job. Dir,
	// LandsInto and LandsIntoName are then empty.
	Unrecorded bool
}

// LayoutOriginRestatedLanding is the creation job origin (MergeLayout.Origin)
// of geometry recorded by a retarget that restated a landing for a workspace
// that had none.
const LayoutOriginRestatedLanding = "workspace.set_parent.restated_landing"

// ParentChange is what a retarget changed: the target before and after.
type ParentChange struct {
	// Workspace is the retargeted workspace.
	Workspace ids.WorkspaceID
	// Before is the target the workspace had.
	Before MergeTarget
	// After is the target it has now.
	After MergeTarget
}

// Edge is the parent edge the side records.
func (t MergeTarget) Edge() ParentEdge {
	return ParentEdge{Parent: t.Parent, Follows: t.ParentFollows}
}
