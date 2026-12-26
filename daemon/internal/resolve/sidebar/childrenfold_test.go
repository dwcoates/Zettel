package sidebar_test

import (
	"testing"

	"zettel/daemon/internal/state/visibilitystate"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/protohelpers/rosterwalk"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/sidebar"
)

// childrenFoldedRegistry is numberingRegistry with the children of its
// workspace "p" (whose open child is "k") folded.
func childrenFoldedRegistry() sidebar.Registry {
	reg := numberingRegistry()
	for i := range reg.Workspaces {
		if reg.Workspaces[i].ID == "p" {
			reg.Workspaces[i].ChildrenFolded = true
		}
	}
	return reg
}

// childrenFoldArm names the fold arm on workspace ID's open row.
func childrenFoldArm(t *testing.T, r sidebar.Resolver, id ids.WorkspaceID) string {
	t.Helper()
	for _, open := range rosterwalk.WorkspaceRows(latest(t, r).GetRepository().GetSpaces()) {
		if open.GetRow().GetWorkspace().GetWorkspace().GetId() != string(id) {
			continue
		}
		fold := open.GetChildrenFold()
		switch {
		case fold == nil:
			return "none"
		case fold.GetCollapsed() != nil:
			return "collapsed"
		case fold.GetExpanded() != nil:
			return "expanded"
		default:
			return "unset"
		}
	}
	t.Fatalf("workspace %s has no open row", id)
	return ""
}

func TestAFoldedParentsChildTabIsWithheldCollapsed(t *testing.T) {
	// Act.
	tabs := sidebar.Tabs(withSpaceLeads(childrenFoldedRegistry()), dlog.NewTestLogger())

	// Assert.
	for _, tab := range tabs {
		want := visibilitystate.Drawn
		if tab.Workspace.ID == "k" || tab.Workspace.ID == "c1" {
			want = visibilitystate.WithheldCollapsed
		}
		if tab.Withheld != want {
			t.Fatalf("%s's tab = %v, want %v", tab.Workspace.ID, tab.Withheld, want)
		}
	}
}

func TestARowsChildrenFoldIsStatedOnlyWhenItHasChildren(t *testing.T) {
	tests := []struct {
		name     string
		registry func() sidebar.Registry
		row      ids.WorkspaceID
		want     string
	}{
		{name: "a parent with expanded children is collapsible", registry: numberingRegistry, row: "p", want: "expanded"},
		{name: "a parent with folded children is collapsed", registry: childrenFoldedRegistry, row: "p", want: "collapsed"},
		{name: "a row with no children states no fold", registry: numberingRegistry, row: "a1", want: "none"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			r, _ := newResolver(t)

			// Act.
			r.SetRegistry(tt.registry())

			// Assert.
			if got := childrenFoldArm(t, r, tt.row); got != tt.want {
				t.Fatalf("children fold of %s = %s, want %s", tt.row, got, tt.want)
			}
		})
	}
}

func TestAColdGatedParentsChildrenAreFoldedWhileItsGateStands(t *testing.T) {
	tests := []struct {
		name     string
		registry func() sidebar.Registry
		gated    bool
		want     string
	}{
		{name: "a gated parent with expanded children is collapsed", registry: numberingRegistry, gated: true, want: "collapsed"},
		{name: "a gated parent with folded children stays collapsed", registry: childrenFoldedRegistry, gated: true, want: "collapsed"},
		{name: "an answered gate restores the expanded children", registry: numberingRegistry, gated: false, want: "expanded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			r, _ := newResolver(t)
			r.SetRegistry(tt.registry())
			r.SetColdGate("p", &frontendv1.FeedId{Value: "cold-gate:p"}, gateCard(1))
			if !tt.gated {
				r.SetColdGate("p", nil, nil)
			}

			// Act.
			got := childrenFoldArm(t, r, "p")

			// Assert.
			if got != tt.want {
				t.Fatalf("children fold of p = %s, want %s", got, tt.want)
			}
		})
	}
}
