package sidebar

import (
	"slices"
	"testing"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/visibilitystate"
	"zettel/daemon/internal/state/workspacestate"
)

// TestDropIdleSubsections pins which subsections' headers a folded repository
// loses, and that the tree handed in, which every render shares, is never
// written.
func TestDropIdleSubsections(t *testing.T) {
	visible := map[ids.WorkspaceID]visibilitystate.Visibility{"w-shown": visibilitystate.UnselectedVisible}
	leaf := func(id ids.WorkspaceID) openNode { return openNode{ws: workspacestate.Workspace{ID: id}} }
	subsection := func(id ids.WorkspaceID, members ...openNode) openNode {
		return openNode{ws: workspacestate.Workspace{ID: id}, space: &openSpace{kind: workspacestate.SpaceSubsection}, children: members}
	}
	repository := func(folded bool, children ...openNode) openNode {
		return openNode{ws: workspacestate.Workspace{ID: "lead", ChildrenFolded: folded}, space: &openSpace{kind: workspacestate.SpaceRepository}, children: children}
	}
	idle, shown := subsection("s-idle", leaf("w-idle")), subsection("s-shown", leaf("w-shown"))
	tests := []struct {
		name   string
		spaces []openNode
		// want are the ids of the first space's children.
		want        []ids.WorkspaceID
		wantDropped bool
	}{
		{name: "an unfolded repository keeps every subsection", spaces: []openNode{repository(false, idle, shown)},
			want: []ids.WorkspaceID{"s-idle", "s-shown"}},
		{name: "a folded repository loses its idle subsection", spaces: []openNode{repository(true, idle, shown)},
			want: []ids.WorkspaceID{"s-shown"}, wantDropped: true},
		{name: "a folded repository with no idle subsection keeps its children", spaces: []openNode{repository(true, leaf("w-idle"), shown)},
			want: []ids.WorkspaceID{"w-idle", "s-shown"}},
		{name: "two folded repositories each lose their own", spaces: []openNode{repository(true, idle, shown), repository(true, idle)},
			want: []ids.WorkspaceID{"s-shown"}, wantDropped: true},
	}
	childIDs := func(node openNode) []ids.WorkspaceID {
		var out []ids.WorkspaceID
		for _, child := range node.children {
			out = append(out, child.ws.ID)
		}
		return out
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var before [][]ids.WorkspaceID
			for _, space := range tt.spaces {
				before = append(before, childIDs(space))
			}

			// Act
			got, dropped := dropIdleSubsections(tt.spaces, visible)

			// Assert
			if dropped != tt.wantDropped || !slices.Equal(childIDs(got[0]), tt.want) {
				t.Fatalf("dropIdleSubsections = %v, dropped %v; want %v, dropped %v", childIDs(got[0]), dropped, tt.want, tt.wantDropped)
			}
			for i, space := range tt.spaces {
				if after := childIDs(space); !slices.Equal(after, before[i]) {
					t.Fatalf("space %d of the shared tree now holds %v, want it unwritten: %v", i, after, before[i])
				}
			}
		})
	}
}
