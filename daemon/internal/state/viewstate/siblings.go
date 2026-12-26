package viewstate

import (
	"zettel/daemon/internal/state/workspacestate"
)

// Siblings are the open workspaces that share WS's parent: the other children
// of the workspace that owns it, in ALL's order. A workspace with no parent has
// none.
func Siblings(all []workspacestate.Workspace, ws workspacestate.Workspace) []workspacestate.Workspace {
	if ws.Parent == nil {
		return nil
	}
	var out []workspacestate.Workspace
	for _, other := range all {
		if other.ID == ws.ID || other.Finished || other.Parent == nil || *other.Parent != *ws.Parent {
			continue
		}
		out = append(out, other)
	}
	return out
}
