package workspaceapi

import (
	"zettel/daemon/internal/state/workspacestate"
)

// The rename's refusals of a move (zettel.v1.SetWorkspaceNameError).
const (
	// ArmMerging refuses a rename of a workspace a merge holds or names.
	ArmMerging = "merging"
	// ArmBranchPublished refuses a rename of a workspace whose branch tracks
	// a remote branch, carrying its `upstream`.
	ArmBranchPublished = "branch_published"
	// ArmBranchExists refuses a rename to a name a git branch no workspace
	// holds already has, carrying the `branch`.
	ArmBranchExists = "branch_exists"
	// ArmDirectoryExists refuses a rename whose worktree directory already
	// exists, or a CreateProject whose directory already has something
	// standing at it, carrying the `dir`.
	ArmDirectoryExists = "directory_exists"
	// ArmMoving refuses a rename while the workspace's previous rename moves
	// its branch and directory.
	ArmMoving = "moving"
)

// MoveState is where a rename's move stands (SetWorkspaceNameMove).
type MoveState int

// The states of a rename's move.
const (
	// MoveNone moves nothing: the branch and the directory carry the name
	// already, or are the repository's own.
	MoveNone MoveState = iota
	// MoveOwed is recorded and runs at the workspace's next freeness.
	MoveOwed
	// MoveMoved ran before the answer.
	MoveMoved
)

// Renamed is a rename's outcome.
type Renamed struct {
	// Name is the name the workspace now has.
	Name string
	// Move is where the move of its branch and directory stands.
	Move MoveState
	// To is where the branch and the directory move, set unless Move is
	// MoveNone.
	To workspacestate.MoveTarget
}
