package sidebar

import (
	"slices"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/visibilitystate"
	"zettel/daemon/internal/state/workspacestate"
)

// dropIdleSubsections answers SPACES without the subsection headers a folded
// repository has no reason to draw: a subsection under a folded repository is
// drawn only while something in it is visible, its lead or any workspace of
// its family (VISIBLE, the render's own derivation, resolveVisibility). An
// unfolded repository draws every subsection, empty ones included, so a
// workspace can be dragged into one (repositoryView). The one-shots space and
// the merge queue's have their own rules for standing at all.
//
// SPACES IS THE KEPT TREE'S (keptTree), so it is never written: the answer is
// SPACES itself, or a copy that draws fewer headers, and whether it is one.
func dropIdleSubsections(spaces []openNode, visible map[ids.WorkspaceID]visibilitystate.Visibility) ([]openNode, bool) {
	idle := func(child openNode) bool {
		return child.space != nil && child.space.kind == workspacestate.SpaceSubsection && !anyVisible(child, visible)
	}
	out, dropped := spaces, false
	for i := range spaces {
		if !spaces[i].ws.ChildrenFolded || !slices.ContainsFunc(spaces[i].children, idle) {
			continue
		}
		if !dropped {
			out, dropped = slices.Clone(spaces), true
		}
		out[i].children = slices.DeleteFunc(slices.Clone(spaces[i].children), idle)
	}
	return out, dropped
}

// anyVisible reports whether NODE's workspace or any workspace of its family
// is visible.
func anyVisible(node openNode, visible map[ids.WorkspaceID]visibilitystate.Visibility) bool {
	if visible[node.ws.ID].Visible() {
		return true
	}
	return slices.ContainsFunc(flatten(node.children, node.blocks), func(child openNode) bool { return anyVisible(child, visible) })
}
