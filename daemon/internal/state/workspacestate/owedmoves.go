package workspacestate

import (
	"errors"

	"zettel/daemon/internal/ids"
)

// MoveTarget is where a rename moves a workspace: the branch and the worktree
// directory its new name resolves to.
type MoveTarget struct {
	Branch string
	Dir    string
}

// OwedMove is the move a rename owes a workspace.
type OwedMove struct {
	Workspace ids.WorkspaceID
	// From is the branch and the directory the workspace had when the move
	// was first owed: what the move moves away from.
	From MoveTarget
	// To is where it moves to.
	To MoveTarget
	// Moving is set once the move stood the workspace's shim down.
	Moving bool
}

// ErrMoveInFlight refuses a second rename of a workspace whose move has
// already stood its shim down: the move's steps are under way, and the
// rename waits for them to end.
var ErrMoveInFlight = errors.New("the workspace's move is under way")
