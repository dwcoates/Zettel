package turnpath

import (
	"testing"
	"time"

	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/children"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/footer"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/resolve/topbar"
)

// childRowsFeed records every row upserted into a feed, for the children forwarder.
type childRowsFeed struct{ rows []*frontendv1.FeedRow }

func (f *childRowsFeed) UpsertDurableAt(_ ids.WorkspaceID, _ feedid.Feed, row *frontendv1.FeedRow, _ time.Time) bool {
	f.rows = append(f.rows, row)
	return true
}

type discardOpenChildren struct{}

func (discardOpenChildren) SetOpenChildren(ids.WorkspaceID, []footer.OpenChild) {}

func (discardOpenChildren) SetSubscriptions(ids.WorkspaceID, []footer.OpenChild) {}

type discardClosedChildren struct{}

func (discardClosedChildren) SetClosedChildren(ids.WorkspaceID, []topbar.ClosedChild) {}

func TestChildrenForwarderCarriesARegistryToTheBoundTracker(t *testing.T) {
	// Arrange
	feed := &childRowsFeed{}
	f := &childrenForwarder{}
	f.Bind(children.New(children.Deps{Feed: feed, Footer: discardOpenChildren{}, Topbar: discardClosedChildren{},
		Now: time.Now, Log: dlog.NewTestLogger()}))
	parent := ids.WorkspaceID("ws-parent")

	// Act
	f.SetRegistry(sidebar.Registry{Workspaces: []workspacestate.Workspace{{ID: parent}, {ID: "ws-child", Parent: &parent}}})

	// Assert
	if len(feed.rows) != 1 || feed.rows[0].GetChild() == nil {
		t.Fatalf("rows = %v, want the child's bubble drawn", feed.rows)
	}
}

func TestChildrenForwarderPanicsOnAFactBeforeTheTracker(t *testing.T) {
	tests := []struct {
		name string
		call func(f *childrenForwarder)
	}{
		{name: "a registry", call: func(f *childrenForwarder) { f.SetRegistry(sidebar.Registry{}) }},
		{name: "a mark move", call: func(f *childrenForwarder) { f.SetMark("ws-1", sidebar.Mark{Arm: "ready", Tone: "green"}) }},
		{name: "a summary", call: func(f *childrenForwarder) {
			summaryFan{children: f}.children.tracker().SetSummary("ws-1", workspacestate.WorkspaceSummary{})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				// Assert
				if recover() == nil {
					t.Fatal("the fact reached an unbound forwarder without a panic")
				}
			}()

			// Act
			tt.call(&childrenForwarder{})
		})
	}
}

func TestColumnsFanHandsTheColumnsToTheTrackerAndTheTitleToTheRoster(t *testing.T) {
	cases := []struct {
		name    string
		columns topbar.SharedColumns
	}{
		{name: "a title", columns: topbar.SharedColumns{Title: "Fix the footer.", Tokens: "12k", Model: "Sonnet"}},
		{name: "a retracted title", columns: topbar.SharedColumns{Tokens: "12k"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			var children topbar.SharedColumns
			title := "unstated"
			fan := columnsFan{
				children: func(_ ids.WorkspaceID, c topbar.SharedColumns) { children = c },
				title:    func(_ ids.WorkspaceID, s string) { title = s },
			}

			// Act.
			fan.SetSharedColumns("w1", tc.columns)

			// Assert.
			if children != tc.columns || title != tc.columns.Title {
				t.Fatalf("children = %+v, title = %q, want %+v", children, title, tc.columns)
			}
		})
	}
}
