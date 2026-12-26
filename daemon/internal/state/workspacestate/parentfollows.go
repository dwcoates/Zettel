package workspacestate

import (
	"fmt"

	"zettel/daemon/internal/ids"
)

// ParentEdge is a workspace's recorded parent and whether that parent follows
// it. The zero value is a top-level workspace.
type ParentEdge struct {
	// Parent is the recorded parent, nil for a top-level workspace.
	Parent *ids.WorkspaceID
	// Follows is whether Parent follows the workspace. Never set without a
	// Parent.
	Follows bool
}

// TopLevel is the edge of a workspace with no parent.
var TopLevel = ParentEdge{}

// Check fails a following with no parent, which no write may store.
func (e ParentEdge) Check(id ids.WorkspaceID) error {
	if e.Follows && e.Parent == nil {
		return fmt.Errorf("wsm: workspace %s: a parent edge that follows with no parent", id)
	}
	return nil
}
